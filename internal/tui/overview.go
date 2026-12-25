package tui

import (
	"fmt"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"serviceman/internal/config"
	"serviceman/internal/systemd"
)

// overview is what the Overview screen (C-x o) shows of a service. It's read
// again on every status refresh while the screen is open.
type overview struct {
	svc     config.Service
	reading bool
	// stop is how the last run ended; it's looked up in the journal again
	// only when stopKey, the state it's for, has changed.
	stop    foundStop
	stopKey string
}

type overviewMsg struct {
	p       *pager
	detail  systemd.Detail
	stop    foundStop
	stopKey string
	err     error
}

func (m *Model) openOverview(s config.Service) tea.Cmd {
	p := newPager("Overview", s.Unit)
	p.follow, p.loading, p.plain, p.overview = false, true, true, &overview{svc: s}
	m.pager, m.mode = p, modePager
	return p.overview.read(p)
}

// read looks the service up, unless that's still being done.
func (o *overview) read(p *pager) tea.Cmd {
	if o.reading {
		return nil
	}
	o.reading = true
	svc, stop, stopKey := o.svc, o.stop, o.stopKey
	return func() tea.Msg {
		d, err := systemd.ShowDetail(svc.Scope, svc.Unit)
		if key := fmt.Sprint(d.Changed.Unix(), d.NRestarts, d.ActiveState); err == nil && key != stopKey {
			stop, stopKey = findStop(svc, d.Status), key
		}
		return overviewMsg{p, d, stop, stopKey, err}
	}
}

func (m *Model) showOverview(msg overviewMsg) {
	o := msg.p.overview
	o.reading, o.stop, o.stopKey = false, msg.stop, msg.stopKey
	msg.p.loading = false
	if msg.err != nil {
		msg.p.hang, msg.p.offset = nil, 0
		msg.p.setLines([]string{sRed.Render(msg.err.Error())})
		return
	}
	svc := o.svc
	if s := m.cfg.Find(svc.Unit, svc.Scope); s != nil {
		svc = *s // its settings may have changed meanwhile
	}
	lines, hang := m.overviewLines(svc, msg.detail, msg.stop, time.Now())
	msg.p.hang = hang
	msg.p.setLines(lines)
	msg.p.offset = min(msg.p.offset, msg.p.bottomOffset())
}

const overviewLabelW = 13

func (m *Model) overviewLines(s config.Service, d systemd.Detail, stop foundStop, now time.Time) (lines []string, hang []int) {
	add := func(l string, h int) { lines, hang = append(lines, l), append(hang, h) }
	section := func(t string) { add("", 0); add(sHeader.Render(t), 0) }
	// row leaves out what isn't known; the values after the first go below it.
	row := func(name string, values ...string) {
		for i, v := range values {
			if v == "" {
				continue
			}
			if i > 0 {
				name = ""
			}
			add(sDim.Render(pad(name, overviewLabelW))+colGap+v, overviewLabelW+len(colGap))
		}
	}
	list := func(name string, units []string) { row(name, strings.Join(units, ", ")) }

	title := sBold.Render(s.Unit)
	if d.Description != "" && d.Description != s.Unit {
		title += sDim.Render(" — ") + sDesc.Render(d.Description)
	}
	add(title, 0)
	add("", 0)

	state := stateCell(d.Status, true)
	if d.ActiveState == "active" && !d.Since.IsZero() {
		state += fmt.Sprintf(" for %s, since %s", humanDur(now.Sub(d.Since)), clock(d.Since, now))
	}
	if d.NRestarts > 0 {
		state += sYellow.Render(fmt.Sprintf("  restarted %s by systemd", times(d.NRestarts)))
	}
	row("State", state)
	if stop.ok || stop.err != nil {
		why, _ := whyLines(s, d.Status, stop, now)
		row("Last stop", why...)
	}
	row("At boot", atBoot(d.UnitFileState))
	if r, ok := m.nextRuns[s.Key()]; ok {
		row("Timer", fmt.Sprintf("%s, next run in %s (%s)", r.timer, humanDur(r.at.Sub(now)), nextClock(r.at, now)))
	}
	if s.URL != "" {
		row("Health", m.healthCell(s)+"  "+sDim.Render(orDash(m.healthURL(s))))
	}
	if m.cfg.Find(s.Unit, s.Scope) != nil {
		row("Watching", m.watchDetail(s))
	}

	section("PROGRAM")
	row("Command", d.Commands...)
	if d.Replaced {
		row("", "", sYellow.Render("Its file was replaced after the service started: a restart uses the new one"))
	}
	user := d.User
	if user == "" && s.Scope == config.System {
		user = "root"
	}
	row("User", user)
	dir := config.Tilde(d.WorkingDir)
	if d.DirOptional {
		dir += sDim.Render(" (if it exists)")
	}
	row("Directory", dir)
	var envs []string
	for _, e := range d.EnvFiles {
		txt := config.Tilde(e)
		if p := config.EnvFileProblem(e); p != "" {
			txt += sYellow.Render(" (" + p + ")")
		}
		envs = append(envs, txt)
	}
	row("Env files", envs...)
	list("Variables", d.EnvNames)
	row("If it stops", ifItStops(d))
	list("Listens on", d.Listening)

	if d.Usage.Memory > 0 || d.CPU > 0 || d.MemoryMax > 0 || d.CPUQuota > 0 {
		section("RESOURCES")
		mem := orDash(bytesOrNone(d.Usage.Memory))
		if d.MemoryPeak > 0 {
			mem += sDim.Render(", at most ") + humanBytes(d.MemoryPeak)
		}
		row("Memory", mem+sDim.Render("  limit ")+orNone(bytesOrNone(d.MemoryMax)))
		quota := ""
		if d.CPUQuota > 0 {
			quota = fmt.Sprintf("%d%%", d.CPUQuota)
		}
		row("CPU", runDur(d.CPU)+sDim.Render(" in all")+sDim.Render("  limit ")+orNone(quota))
		if d.Tasks > 0 {
			row("Tasks", fmt.Sprint(d.Tasks))
		}
	}

	section("FILES")
	unit := config.Tilde(d.FragmentPath)
	if d.NeedReload {
		unit += sYellow.Render("  changed on disk, systemd hasn't re-read it (M-x \"Reload unit files\")")
	}
	row("Unit file", unit)
	var dropIns []string
	for _, f := range d.DropIns {
		dropIns = append(dropIns, config.Tilde(f))
	}
	row("Overrides", dropIns...)
	if p, _ := m.appConfig(s); p != "" {
		row("App config", config.Tilde(p))
	}
	if fi, err := os.Stat(m.cfg.LogPath(s)); err == nil {
		row("Log file", config.Tilde(m.cfg.LogPath(s))+sDim.Render("  "+humanBytes(uint64(fi.Size()))))
	}

	if len(d.Needs)+len(d.Wants)+len(d.After)+len(d.NeededBy) > 0 {
		section("DEPENDENCIES")
		list("Needs", d.Needs)
		list("Wants", d.Wants)
		list("Starts after", d.After)
		list("Needed by", d.NeededBy)
	}
	return lines, hang
}

func bytesOrNone(n uint64) string {
	if n == 0 {
		return ""
	}
	return humanBytes(n)
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// atBoot is a unit file's state in words.
func atBoot(state string) string {
	switch state {
	case "enabled", "enabled-runtime":
		return sGreen.Render("Starts by itself") + sDim.Render(" ("+state+")")
	case "disabled":
		return "Doesn't start by itself" + sDim.Render(" (disabled)")
	case "static", "indirect":
		return "Starts when something else needs it" + sDim.Render(" ("+state+")")
	case "masked", "masked-runtime":
		return sRed.Render("Can't be started") + sDim.Render(" ("+state+")")
	}
	return state
}

// ifItStops is what systemd does then, by Restart= and its limits.
func ifItStops(d systemd.Detail) string {
	var s string
	switch d.Restart {
	case "":
		return ""
	case "no":
		return "It stays stopped" + sDim.Render(" (Restart=no)")
	case "always":
		s = "systemd starts it again after " + d.RestartWait
	case "on-failure":
		s = "systemd starts it again after " + d.RestartWait + " if it failed"
	default:
		s = "systemd may start it again after " + d.RestartWait
	}
	if d.StartLimit > 0 {
		s += fmt.Sprintf(", but gives up after %d starts in %s", d.StartLimit, d.StartLimitEvery)
	}
	return s + sDim.Render(" (Restart="+d.Restart+")")
}
