package tui

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/muesli/termenv"
	"golang.org/x/sys/unix"

	"serviceman/internal/config"
	"serviceman/internal/health"
	"serviceman/internal/systemd"
	"serviceman/internal/whodis"
)

// The M-x commands that act on a service or the config and have no key.

// parseSignal reads a signal's name or number, as systemctl takes it ("" when
// there's no such signal).
func parseSignal(v string) string {
	v = strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(v)), "SIG")
	if n, err := strconv.Atoi(v); err == nil {
		if name := unix.SignalName(unix.Signal(n)); name != "" {
			return strings.TrimPrefix(name, "SIG")
		}
		return ""
	}
	if unix.SignalNum("SIG"+v) == 0 {
		return ""
	}
	return v
}

// sendSignal is M-x "Send signal".
func (m *Model) sendSignal(svc config.Service) tea.Cmd {
	if !systemd.IsRunning(m.status[svc.Key()].ActiveState) {
		m.setErr("%s isn't running", svc.Unit)
		return nil
	}
	p := newPrompt("Signal for the main process of "+svc.Unit+" (HUP, INT, USR1, TERM, KILL…): ", "")
	p.onSubmit = func(m *Model, v string) tea.Cmd {
		sig := parseSignal(v)
		if sig == "" {
			m.setErr("There's no signal %q", v)
			return nil
		}
		q, i := systemd.ActionCmds(svc.Scope, "kill --kill-whom=main --signal="+sig, svc.Unit)
		return m.runSystemctl(q, i, "send "+sig+" to "+svc.Unit)
	}
	m.prompt = p
	return nil
}

func isMasked(st systemd.Status) bool { return strings.HasPrefix(st.UnitFileState, "masked") }

// mask is M-x "Mask".
func (m *Model) mask(svc config.Service) tea.Cmd {
	st := m.status[svc.Key()]
	if isMasked(st) {
		m.setMsg("%s is masked already", svc.Unit)
		return nil
	}
	// The mask is a link in the place of the unit file, in this directory.
	dir := "/etc/systemd/system"
	if svc.Scope == config.User {
		dir = systemd.UserUnitDir()
	}
	if filepath.Dir(st.FragmentPath) == dir {
		m.setErr("systemd can't mask %s, because its own file is in %s; stop it and turn off starting at boot instead", svc.Unit, config.Tilde(dir))
		return nil
	}
	q, i := systemd.ActionCmds(svc.Scope, "mask", svc.Unit)
	return m.runSystemctlThen(q, i, "mask "+svc.Unit, func(m *Model) tea.Cmd {
		note := ""
		if systemd.IsRunning(st.ActiveState) {
			note = "; it still runs until it's stopped"
		}
		m.setMsg("Nothing can start %s until M-x Unmask%s", svc.Unit, note)
		return m.refreshCmd()
	})
}

// unmask is M-x "Unmask".
func (m *Model) unmask(svc config.Service) tea.Cmd {
	if !isMasked(m.status[svc.Key()]) {
		m.setMsg("%s isn't masked", svc.Unit)
		return nil
	}
	q, i := systemd.ActionCmds(svc.Scope, "unmask", svc.Unit)
	return m.runSystemctl(q, i, "unmask "+svc.Unit)
}

// removeOverrides is M-x "Remove overrides": it deletes the drop-ins that are
// only for this service and that this user made.
func (m *Model) removeOverrides(svc config.Service) tea.Cmd {
	if m.systemRefused(svc) {
		return nil
	}
	files := systemd.OwnDropIns(svc.Unit, m.status[svc.Key()].DropIns)
	if len(files) == 0 {
		m.setMsg("%s has no overrides", svc.Unit)
		return nil
	}
	var names []string
	for _, f := range files {
		names = append(names, filepath.Base(f))
	}
	m.yesOrNo(fmt.Sprintf("Delete %s of %s: %s?", plural(len(files), "override file"), svc.Unit, strings.Join(names, ", ")), func(m *Model) tea.Cmd {
		return m.runSystemctlThen(systemd.RemoveFilesCmd(files), nil, "remove the overrides of "+svc.Unit, func(m *Model) tea.Cmd {
			m.setMsg("Removed the overrides of %s; restart it (r) to apply that", svc.Unit)
			return m.refreshCmd()
		})
	})
	return nil
}

// restartFailed is M-x "Restart failed services".
func (m *Model) restartFailed() tea.Cmd {
	by := map[config.Scope][]string{}
	n := 0
	for _, s := range m.cfg.Services {
		if m.status[s.Key()].ActiveState == "failed" {
			by[s.Scope] = append(by[s.Scope], s.Unit)
			n++
		}
	}
	if n == 0 {
		m.setMsg("No tracked service has failed")
		return nil
	}
	run := func(m *Model, sc config.Scope, then func(*Model) tea.Cmd) tea.Cmd {
		q, i := systemd.RestartFailedCmds(sc, by[sc])
		return m.runSystemctlThen(q, i, "restart "+strings.Join(by[sc], ", "), then)
	}
	switch {
	case len(by[config.User]) == 0:
		return run(m, config.System, nil)
	case len(by[config.System]) == 0:
		return run(m, config.User, nil)
	}
	return run(m, config.User, func(m *Model) tea.Cmd { return run(m, config.System, nil) })
}

// checkHealth is M-x "Check health now".
func (m *Model) checkHealth(svc config.Service) tea.Cmd {
	if svc.URL == "" {
		m.setErr("No URL set for %s (M-x \"Set URL\" sets one)", svc.Unit)
		return nil
	}
	bin, cache := m.status[svc.Key()].ExecPath, m.infoCache
	m.setMsg("Checking %s…", svc.Unit)
	return func() tea.Msg {
		r, ok := health.Check(svc, bin, cache)
		return checkedMsg{svc.Key(), r, ok, healthAnswer(svc, r, ok)}
	}
}

// checkedMsg is what a service answered to "Check health now".
type checkedMsg struct {
	key    string
	result health.Result
	ok     bool
	answer answerMsg
}

func healthAnswer(svc config.Service, r health.Result, ok bool) answerMsg {
	switch {
	case !ok:
		return answerMsg{[]string{fmt.Sprintf("%s's URL is auto, and systemd doesn't know its program yet.", svc.Unit)}, true}
	case r.Note == "no info":
		return answerMsg{[]string{fmt.Sprintf("%s's URL is auto, but its program doesn't answer %s.", svc.Unit, whodis.Command)}, true}
	case r.Note != "":
		return answerMsg{[]string{fmt.Sprintf("%s has no port yet: it picks one on its first start.", svc.Unit)}, true}
	case r.Down():
		return answerMsg{[]string{fmt.Sprintf("%s is down: %s.", svc.Unit, r.Problem()), "Asked " + r.URL}, true}
	}
	state := "is healthy"
	if r.Code >= 400 {
		state = "answers, but not as expected"
	}
	return answerMsg{[]string{fmt.Sprintf("%s %s: %d in %d ms.", svc.Unit, state, r.Code, r.Dur.Milliseconds()), "Asked " + r.URL}, r.Code >= 400}
}

// urlOf is the service's health URL. When there's none it says why, and
// returns "".
func (m *Model) urlOf(s config.Service) string {
	if s.URL == "" {
		m.setErr("No URL set for %s (M-x \"Set URL\" sets one)", s.Unit)
		return ""
	}
	u := m.healthURL(s)
	if u == "" {
		m.setErr("%s's URL is auto, and its server has no port yet (it picks one on its first start)", s.Unit)
	}
	return u
}

// copyText puts text on the clipboard of the terminal ServiceMan is shown in,
// also over SSH, with an escape sequence (OSC 52).
var copyText = termenv.Copy

// copyURL is M-x "Copy URL".
func (m *Model) copyURL(s config.Service) tea.Cmd {
	if u := m.urlOf(s); u != "" {
		copyText(u)
		m.setMsg("Copied %s (if the terminal allows it)", u)
	}
	return nil
}

// editConfig is M-x "Edit ServiceMan config".
func (m *Model) editConfig() tea.Cmd {
	path := config.Path()
	return m.withEditor("edit "+config.Tilde(path), func(e string) (*exec.Cmd, error) { return systemd.EditFileCmd(e, path), nil }, func(m *Model) tea.Cmd {
		cfg, err := config.Load()
		if err != nil {
			m.setErr("The config has a mistake, so the old one stays in use: %v", err)
			return nil
		}
		m.cfg = cfg
		m.clampCursor()
		m.setMsg("Using the new config")
		return tea.Batch(m.refreshCmd(), m.healthCmd())
	})
}
