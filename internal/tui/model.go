// Package tui is the ServiceMan terminal interface (Bubble Tea, Emacs keys).
package tui

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"serviceman/internal/config"
	"serviceman/internal/configfile"
	"serviceman/internal/daemon"
	"serviceman/internal/health"
	"serviceman/internal/systemd"
	"serviceman/internal/watcher"
	"serviceman/internal/whodis"
)

type mode int

const (
	modeList mode = iota
	modePager
	modePicker
	modeForm
	modeBinPicker
	modeProblems
	modeTimers
	modeHistory
	modeResources
)

type Model struct {
	cfg  *config.Config
	w, h int
	mode mode

	cursor, offset int
	filter         string

	status      map[string]systemd.Status
	health      map[string]health.Result
	watch       map[string]watcher.State
	daemonState string
	daemonBusy  bool // a D toggle is in flight
	daemonOld   bool // still installed as serviceman-logger.service
	statusErr   string
	failed      []systemd.Failed // every failed unit of both scopes, tracked or not
	failedErr   error
	failedKnown bool // failed has been read at least once
	// refreshSeq numbers status refreshes; statusSeq is the newest one shown.
	// They differ while a refresh is running, and an older refresh that
	// finishes late is dropped.
	refreshSeq, statusSeq int

	msg     string
	msgErr  bool
	msgKeep bool // msg is an answer (setAnswer): it stays until the next key
	msgSeq  int  // bumped by setMsg/setErr so each message gets its own 5 s timer
	prefix  string

	// showPreview shows the unit preview in the New/Edit Service form. It's
	// hidden until C-c C-p turns it on, and stays that way for the next forms
	// of the session.
	showPreview bool

	// units is the last list of all service units for Track Services, and
	// unitsLoading is set while one is being made (loadUnitsCmd).
	units        *pickerLoadedMsg
	unitsLoading bool
	// unitInfo is what the user units' binaries said with whodis,
	// by service key (unitInfoCmd, after each unit list).
	unitInfo map[string]unitInfo

	prompt    *prompt
	pager     *pager
	picker    *picker
	bins      *binPicker
	form      *form
	problems  *problems
	timers    *timerList
	history   *historyList
	resources *resources

	// nextRuns is when timers next start services, for the ones in the list.
	nextRuns map[string]nextRun

	// runs is what the journal says about the runs looked at in Problems or
	// Timers since it was opened.
	runs map[string]*runInfo

	// infoCache holds binaries' answers to whodis, so the pickers,
	// redrawn every few seconds, run each binary once (nil: no caching).
	infoCache *whodis.Cache
}

func Run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	m := &Model{cfg: cfg, status: map[string]systemd.Status{}, health: map[string]health.Result{},
		infoCache: &whodis.Cache{}}
	if len(cfg.Services) == 0 {
		m.setMsg("No services tracked yet — press t to add existing ones, c to create one, ? for help")
	}
	if v, err := configfile.FileVersion(config.Path()); err == nil && v < config.CurrentVersion {
		m.setErr("The config is version %d, current is %d — run `serviceman config update` to add the new settings", v, config.CurrentVersion)
	}
	_, err = tea.NewProgram(m, tea.WithAltScreen()).Run()
	return err
}

// ------------------------------------------------------------------ messages

type tickMsg struct{}
type statusMsg struct {
	seq    int
	status map[string]systemd.Status
	watch  map[string]watcher.State
	daemon string
	legacy bool // the ServiceMan daemon still runs as serviceman-logger.service
	err    error

	failed    []systemd.Failed
	failedErr error

	timers    []systemd.Timer // when any was wanted (see refreshCmd)
	timersErr error
	timersAll bool // they are all the timers, with their units' status
}
type actionDoneMsg struct {
	desc  string
	err   error
	after func(m *Model) tea.Cmd
}
type daemonDoneMsg struct{ actionDoneMsg }

// execMsg hands the terminal to an interactive command: the sudo fallback
// when sudo wants a password, or an editor.
type execMsg struct {
	cmd   *exec.Cmd
	desc  string
	after func(m *Model) tea.Cmd
}

func tick() tea.Cmd {
	return tea.Tick(2*time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m *Model) Init() tea.Cmd {
	s := m.msgSeq // the startup message expires too
	clear := tea.Tick(msgTimeout, func(time.Time) tea.Msg { return clearMsgMsg{s} })
	return tea.Batch(m.refreshCmd(), m.healthCmd(), m.loadUnitsCmd(), tick(), healthTick(), clear)
}

func (m *Model) refreshCmd() tea.Cmd {
	m.refreshSeq++
	seq := m.refreshSeq
	svcs := append([]config.Service(nil), m.cfg.Services...)
	allTimers := m.timers != nil
	return func() tea.Msg {
		msg := statusMsg{seq: seq}
		done := make(chan struct{})
		go func() {
			msg.failed, msg.failedErr = systemd.ListFailed()
			close(done)
		}()
		msg.status, msg.daemon, msg.legacy, msg.err = fetchStatus(svcs)
		msg.watch, _ = watcher.LoadStates(config.WatchStatePath())
		if allTimers || runByTimer(msg.status) {
			msg.timers, msg.timersErr = systemd.ListTimers(allTimers)
			msg.timersAll = allTimers
		}
		<-done
		return msg
	}
}

// fetchStatus gets the status of the tracked services and the ServiceMan
// daemon's state. When user services are tracked, the daemon's unit goes
// into the same systemctl --user show, which saves a systemctl per refresh.
func fetchStatus(svcs []config.Service) (status map[string]systemd.Status, daemonState string, legacy bool, err error) {
	u := daemon.InstalledUnit()
	if u == "" {
		status, err = systemd.ShowServices(svcs)
		return status, "not installed", false, err
	}
	legacy = u == daemon.LegacyUnitName
	self := config.Service{Unit: u, Scope: config.User}
	user, tracked := false, false
	for _, s := range svcs {
		user = user || s.Scope == config.User
		tracked = tracked || s.Key() == self.Key()
	}
	if !user {
		// Asked on its own so that a user manager that can't be reached (no session
		// bus) doesn't become the list's error.
		ch := make(chan string, 1)
		go func() { ch <- systemd.IsActive(config.User, u) }()
		status, err = systemd.ShowServices(svcs)
		return status, <-ch, legacy, err
	}
	status, err = systemd.ShowServices(append(svcs, self))
	daemonState = status[self.Key()].ActiveState
	if !tracked {
		delete(status, self.Key())
	}
	return status, daemonState, legacy, err
}

// ------------------------------------------------------------------ helpers

func (m *Model) setMsg(format string, a ...any) {
	m.msg, m.msgErr, m.msgKeep = fmt.Sprintf(format, a...), false, false
	m.msgSeq++
}
func (m *Model) setErr(format string, a ...any) {
	m.msg, m.msgErr, m.msgKeep = fmt.Sprintf(format, a...), true, false
	m.msgSeq++
}

// msgTimeout is how long an echo-area message stays before the key
// reference comes back. Errors and answers don't expire; the next key clears
// them.
const msgTimeout = 5 * time.Second

type clearMsgMsg struct{ seq int }

// rows returns the tracked services matching the current filter.
func (m *Model) rows() []config.Service {
	if m.filter == "" {
		return m.cfg.Services
	}
	var out []config.Service
	for _, s := range m.cfg.Services {
		st := m.status[s.Key()]
		if matchAll(m.filter, s.Unit+" "+st.Description+" "+string(s.Scope)) {
			out = append(out, s)
		}
	}
	return out
}

func matchAll(query, hay string) bool {
	hay = strings.ToLower(hay)
	for _, t := range strings.Fields(strings.ToLower(query)) {
		if !strings.Contains(hay, t) {
			return false
		}
	}
	return true
}

func (m *Model) selected() *config.Service {
	rows := m.rows()
	if m.cursor < 0 || m.cursor >= len(rows) {
		return nil
	}
	s := rows[m.cursor]
	return &s
}

func (m *Model) clampCursor() {
	n := len(m.rows())
	if m.cursor >= n {
		m.cursor = n - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
}

func (m *Model) updateConfig(fn func(*config.Config)) error {
	c, err := config.Update(fn)
	if err != nil {
		m.setErr("config: %v", err)
		return err
	}
	m.cfg = c
	m.clampCursor()
	return nil
}

// updateService changes the tracked service svc in the config (nothing when
// it's no longer tracked).
func (m *Model) updateService(svc config.Service, fn func(*config.Service)) error {
	return m.updateConfig(func(c *config.Config) {
		if s := c.Find(svc.Unit, svc.Scope); s != nil {
			fn(s)
		}
	})
}

// withEditor builds a command around the editor and hands it the terminal.
// The editor is looked up off the UI goroutine: without one configured,
// that runs emacsclient, which may take up to 1.5 s.
func (m *Model) withEditor(desc string, build func(editor string) (*exec.Cmd, error), after func(m *Model) tea.Cmd) tea.Cmd {
	configured := m.cfg.Editor
	return func() tea.Msg {
		cmd, err := build(systemd.ResolveEditor(configured))
		if err != nil {
			return actionDoneMsg{desc: desc, err: err}
		}
		return execMsg{cmd, desc, after}
	}
}

// editorCmd is withEditor for a command that can't fail to build.
func (m *Model) editorCmd(desc string, build func(editor string) *exec.Cmd) tea.Cmd {
	return m.withEditor(desc, func(e string) (*exec.Cmd, error) { return build(e), nil }, nil)
}

// runSystemctl runs quick; if sudo needs a password, hands the terminal to
// the interactive variant.
func (m *Model) runSystemctl(quick, inter *exec.Cmd, desc string) tea.Cmd {
	return m.runSystemctlThen(quick, inter, desc, nil)
}

// runSystemctlThen is runSystemctl with a follow-up run on success.
func (m *Model) runSystemctlThen(quick, inter *exec.Cmd, desc string, after func(m *Model) tea.Cmd) tea.Cmd {
	m.setMsg("%s…", desc)
	return func() tea.Msg {
		needAuth, err := systemd.RunQuick(quick)
		if needAuth && inter != nil {
			return execMsg{inter, desc, after}
		}
		return actionDoneMsg{desc: desc, err: err, after: after}
	}
}

func (m *Model) execInteractive(cmd *exec.Cmd, desc string, after func(m *Model) tea.Cmd) tea.Cmd {
	return tea.ExecProcess(cmd, func(err error) tea.Msg { return actionDoneMsg{desc: desc, err: err, after: after} })
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// ------------------------------------------------------------------ update

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if c, ok := msg.(clearMsgMsg); ok {
		// Only the latest message expires; errors, answers and prefix prompts
		// like "C-x-" stay until the next key.
		if c.seq == m.msgSeq && m.prefix == "" && !m.msgErr && !m.msgKeep {
			m.msg, m.msgErr = "", false
		}
		return m, nil
	}
	seq := m.msgSeq
	cmd := m.update(msg)
	if m.msgSeq != seq && m.msg != "" && !m.msgErr {
		s := m.msgSeq
		cmd = tea.Batch(cmd, tea.Tick(msgTimeout, func(time.Time) tea.Msg { return clearMsgMsg{s} }))
	}
	return m, cmd
}

func (m *Model) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		return nil

	case tickMsg:
		if m.refreshSeq != m.statusSeq {
			return tick() // the last refresh is still running (systemd is slow): don't stack another
		}
		return tea.Batch(m.refreshCmd(), tick())

	case healthTickMsg:
		return tea.Batch(m.healthCmd(), healthTick())

	case statusMsg:
		if msg.seq < m.statusSeq {
			return nil // an older refresh that finished after a newer one
		}
		m.statusSeq = msg.seq
		m.status, m.watch, m.daemonOld = msg.status, msg.watch, msg.legacy
		if !m.daemonBusy { // keep showing "activating"/"deactivating" until D finishes
			m.daemonState = msg.daemon
		}
		m.statusErr = ""
		if msg.err != nil {
			m.statusErr = msg.err.Error()
		}
		m.nextRuns = nextRuns(msg.timers)
		cmd := m.setFailed(msg.failed, msg.failedErr)
		if m.timers != nil && msg.timersAll {
			cmd = tea.Batch(cmd, m.setTimers(msg.timers, msg.timersErr))
		}
		if m.resources != nil {
			cmd = tea.Batch(cmd, m.resources.read(m))
		}
		if m.history != nil {
			cmd = tea.Batch(cmd, m.history.read())
		}
		if m.pager != nil && m.pager.overview != nil {
			cmd = tea.Batch(cmd, m.pager.overview.read(m.pager))
		}
		if m.bins != nil {
			return tea.Batch(cmd, m.bins.reloadCmd(m)) // pick up newly deployed binaries and service changes
		}
		return cmd

	case runInfoMsg:
		if m.runs != nil {
			m.runs[msg.key] = msg.info
		}
		return nil

	case answerMsg:
		m.setAnswer(msg)
		return nil

	case binsLoadedMsg:
		if m.bins == msg.p { // still the same picker
			m.bins.reloading = false
			m.bins.apply(msg.entries, msg.err)
		}
		return nil

	case serviceInfoMsg:
		m.applyServiceInfo(msg)
		return nil
	case healthMsg:
		m.health = msg
		return nil

	case checkedMsg:
		if m.health == nil {
			m.health = map[string]health.Result{}
		}
		if msg.ok { // the HEALTH column says the same
			m.health[msg.key] = msg.result
		}
		m.setAnswer(msg.answer)
		return nil

	case daemonDoneMsg:
		m.daemonBusy = false
		return m.update(msg.actionDoneMsg)

	case execMsg:
		return m.execInteractive(msg.cmd, msg.desc, msg.after)

	case actionDoneMsg:
		switch {
		case msg.err == nil:
			m.setMsg("%s: done", msg.desc)
		case exitCode(msg.err) == 3:
			m.setMsg("%s: cancelled", msg.desc)
		default:
			m.setErr("%s: %v", msg.desc, msg.err)
		}
		cmds := []tea.Cmd{m.refreshCmd()}
		if msg.after != nil && msg.err == nil {
			cmds = append(cmds, msg.after(m))
		}
		return tea.Batch(cmds...)

	case staticLoadedMsg:
		if m.pager == msg.p { // the viewer wasn't closed meanwhile
			msg.p.loading = false
			msg.p.setLines(msg.lines)
		}
		return nil

	case resourcesMsg:
		if m.resources == msg.p {
			m.resources.set(msg)
		}
		return nil

	case askLimitMsg:
		if msg.err != nil {
			m.setErr("%v", msg.err)
		} else if m.prompt == nil {
			msg.ask(m, msg.usage)
		}
		return nil

	case historyMsg:
		if m.history == msg.list {
			m.history.set(msg)
		}
		return nil

	case overviewMsg:
		if m.pager == msg.p {
			m.showOverview(msg)
		}
		return nil

	case logLinesMsg, logEndMsg:
		if m.pager != nil {
			return m.pager.handleStream(msg)
		}
		return nil

	case pickerLoadedMsg:
		m.units, m.unitsLoading = &msg, false
		if m.picker != nil {
			m.picker.loaded(msg)
		}
		return m.unitInfoCmd(msg.entries)
	case unitInfoMsg:
		m.unitInfo = msg
		return nil

	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return nil
}

func (m *Model) quit() tea.Cmd {
	if m.pager != nil {
		m.pager.stop()
	}
	return tea.Quit
}

// ------------------------------------------------------------------ view

func (m *Model) View() string {
	if m.w == 0 {
		return ""
	}
	footer := m.footer()
	bodyH := m.h - strings.Count(footer, "\n") - 1
	var body string
	switch {
	case m.paletteOpen():
		body = m.paletteView(m.w, bodyH)
	case m.screensOpen():
		body = m.screensView(m.w, bodyH)
	case m.mode == modePager:
		body = m.pager.view(m.w, bodyH)
	case m.mode == modePicker:
		body = m.picker.view(m, m.w, bodyH)
	case m.mode == modeBinPicker:
		body = m.bins.view(m, m.w, bodyH)
	case m.mode == modeForm:
		body = m.form.view(m, m.w, bodyH)
	case m.mode == modeTimers:
		body = m.timers.view(m, m.w, bodyH)
	case m.mode == modeResources:
		body = m.resources.view(m, m.w, bodyH)
	case m.mode == modeHistory:
		body = m.history.view(m, m.w, bodyH)
	case m.mode == modeProblems:
		body = m.problems.view(m, m.w, bodyH)
	default:
		body = m.listView(m.w, bodyH)
	}
	// Force the body to exactly bodyH lines so the footer stays put.
	lines := strings.Split(body, "\n")
	if len(lines) > bodyH {
		lines = lines[:bodyH]
	}
	for len(lines) < bodyH {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n") + "\n" + footer
}
