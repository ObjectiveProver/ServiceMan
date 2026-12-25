package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"serviceman/internal/config"
	"serviceman/internal/systemd"
)

// timerList is the Timers screen (C-x t): every timer, when it runs next and
// how its last run ended. While it's open, each status refresh brings the
// timers too.
type timerList struct {
	timers         []systemd.Timer
	err            error
	known          bool // the timers have been read
	cursor, offset int
	listH          int
	// first is the service selected in the services list: its timer is
	// selected when the timers arrive.
	first *config.Service
}

func (m *Model) openTimers() tea.Cmd {
	m.timers, m.runs, m.mode = &timerList{first: m.selected()}, map[string]*runInfo{}, modeTimers
	return m.refreshCmd()
}

func timerService(t systemd.Timer) config.Service {
	return config.Service{Unit: t.Activates, Scope: t.Scope}
}

// setTimers takes a new list of timers. The selected one stays selected.
func (m *Model) setTimers(timers []systemd.Timer, err error) tea.Cmd {
	p := m.timers
	at := -1
	if sel := p.selected(); sel != nil {
		at = slices.IndexFunc(timers, func(t systemd.Timer) bool { return t.Unit == sel.Unit && t.Scope == sel.Scope })
	} else if p.first != nil {
		at = slices.IndexFunc(timers, func(t systemd.Timer) bool { return timerService(t).Key() == p.first.Key() })
	}
	p.timers, p.err, p.known, p.first = timers, err, true, nil
	p.cursor = max(0, min(p.cursor, len(timers)-1))
	if at >= 0 {
		p.cursor = at
	}
	return p.infoCmd(m)
}

func (p *timerList) selected() *systemd.Timer {
	if p.cursor < 0 || p.cursor >= len(p.timers) {
		return nil
	}
	return &p.timers[p.cursor]
}

// timerRunKey tells one run of a timer's unit from the next.
func timerRunKey(t systemd.Timer) string {
	return fmt.Sprintf("%s@%d/%d", timerService(t).Key(), t.Service.RunStarted.Unix(), t.Service.Changed.Unix())
}

// infoCmd reads the journal about the selected timer's last run.
func (p *timerList) infoCmd(m *Model) tea.Cmd {
	t := p.selected()
	if t == nil || t.Activates == "" {
		return nil
	}
	return m.runInfoCmd(timerRunKey(*t), timerService(*t), t.Service)
}

func (p *timerList) key(m *Model, msg tea.KeyMsg) tea.Cmd {
	k := msg.String()
	if c, ok := listNav(k, p.cursor, len(p.timers), p.listH-1); ok {
		p.cursor = c
		return p.infoCmd(m)
	}
	switch k {
	case "q", "ctrl+g", "esc":
		m.timers, m.mode = nil, modeList
		return m.refreshCmd()
	case "g":
		m.setMsg("Refreshed")
		return m.refreshCmd()
	case "enter", "i", "r", "s":
	default:
		m.setErr("%s is undefined in Timers (q to go back)", emacsKey(k))
		return nil
	}

	t := p.selected()
	if t == nil {
		m.setErr("No timer selected")
		return nil
	}
	svc := timerService(*t)
	switch k {
	case "r":
		if systemd.IsRunning(t.Service.ActiveState) {
			m.setMsg("%s is already running", svc.Unit)
			return nil
		}
		// Not waiting for it: a backup, for example, takes its time.
		q, i := systemd.ActionCmds(svc.Scope, "start --no-block", svc.Unit)
		return m.runSystemctlThen(q, i, "start "+svc.Unit, func(m *Model) tea.Cmd {
			m.setMsg("Started %s; this screen shows how it ends", svc.Unit)
			return nil
		})
	case "s":
		if t.Status.UnitFileState == "masked" {
			m.setErr("%s is masked: systemctl unmask lets it be turned on", t.Unit)
			return nil
		}
		on := !t.On()
		q, i := systemd.TimerCmds(*t, on)
		return m.runSystemctl(q, i, "turn "+map[bool]string{true: "on ", false: "off "}[on]+t.Unit)
	}
	var cmd tea.Cmd
	if k == "enter" {
		cmd = m.startLogStream(svc)
	} else {
		cmd = m.showStatus(svc)
	}
	m.pager.back = modeTimers
	return cmd
}

// scheduleWords is when a timer runs, in words.
func scheduleWords(st systemd.Status, random string) string {
	s := strings.Join(st.Schedule, ", ")
	if s != "" && st.RandomDelay != "" {
		s += fmt.Sprintf(random, st.RandomDelay)
	}
	return s
}

// runResult is how the last run of a timer's unit went, for the list.
func runResult(t systemd.Timer, now time.Time) string {
	s := t.Service
	switch {
	case systemd.IsRunning(s.ActiveState):
		out := "◐ running"
		if !s.RunStarted.IsZero() {
			out += ", " + humanDur(now.Sub(s.RunStarted))
		}
		return sYellow.Render(out)
	case s.ActiveState == "failed":
		return sRed.Render("✖ " + s.Stop().Cause())
	case s.RunStarted.IsZero() || s.RunTime == 0: // not since the computer started
		return sDim.Render("-")
	case s.Stop().Asked:
		return sDim.Render("○ stopped")
	}
	return sGreen.Render("✓ ok, " + runDur(s.RunTime))
}

func (p *timerList) view(m *Model, w, h int) string {
	n := len(p.timers)
	var left []string
	if n > 0 {
		left = append(left, sDim.Render(plural(n, "timer")))
	}
	if p.err != nil {
		left = append(left, sRed.Render(trunc(p.err.Error(), w/2)))
	}
	var b strings.Builder
	b.WriteString(topBar(w, "Timers", left, "") + "\n")
	if n == 0 {
		switch {
		case !p.known:
			b.WriteString(gutter + sDim.Render("Loading…"))
		case p.err == nil:
			b.WriteString(gutter + sDim.Render("There are no timers."))
		}
		return b.String()
	}

	const timeW, resultW = 11, 24
	unitW := len("UNIT")
	for _, t := range p.timers {
		unitW = max(unitW, ansi.StringWidth(t.Unit))
	}
	unitW = min(unitW, max(12, w/3))
	b.WriteString(sHeader.Render(gutter+pad("UNIT", unitW)+colGap+pad("SCOPE", 5)+colGap+pad("NEXT", timeW)+colGap+
		pad("LAST", timeW)+colGap+pad("LAST RESULT", resultW)+colGap+"SCHEDULE") + "\n")

	// Half of the screen for the list, the rest for the selected timer.
	h -= 3 // title, separator, column header
	p.listH = max(1, min(n, max(3, h/2)))
	p.offset = scrollTo(p.cursor, p.offset, p.listH, n)
	now := time.Now()
	for i := p.offset; i < p.offset+p.listH; i++ {
		t := p.timers[i]
		here := i == p.cursor
		unit := pad(t.Unit, unitW)
		switch {
		case here:
			unit = sHighlight.Render(unit)
		case !t.On():
			unit = sDim.Render(unit)
		}
		next, last := sDim.Render("-"), sDim.Render("-")
		switch {
		case t.Status.UnitFileState == "masked":
			next = sDim.Render("masked")
		case !t.On():
			next = sDim.Render("off")
		case !t.Next.IsZero():
			next = "in " + humanDur(t.Next.Sub(now))
		}
		if at := t.LastRun(); !at.IsZero() {
			last = humanDur(now.Sub(at)) + " ago"
		}
		line := cursorMark(here) + unit + colGap + pad(scopeLabel(t.Scope), 5) + colGap + pad(next, timeW) + colGap + pad(last, timeW) + colGap +
			pad(runResult(t, now), resultW) + colGap + sDim.Render(scheduleWords(t.Status, " + up to %s"))
		b.WriteString(trunc(line, w) + "\n")
	}
	b.WriteString(strings.Join(p.detail(m, w, h-p.listH, now), "\n"))
	return b.String()
}

// detail is the lower part of the screen, h lines at most: the selected
// timer in words, its unit's last run and the end of its journal.
func (p *timerList) detail(m *Model, w, h int, now time.Time) []string {
	t := p.selected()
	if t == nil {
		return nil
	}
	out := []string{rule(w), unitTitle(t.Unit, t.Status.Description, w)}

	runs := "Runs " + orDash(t.Activates)
	if s := scheduleWords(t.Status, ", at a random moment up to %s later"); s != "" {
		runs += ": " + s
	}
	runs += "."
	if t.Status.Persistent {
		runs += " A run missed while the computer was off is made up for."
	}
	next := ""
	switch {
	case t.Status.UnitFileState == "masked":
		next = "It's masked: it can't be turned on."
	case !t.On():
		next = "It's off: it runs nothing until it's turned on."
	case !t.Next.IsZero():
		next = fmt.Sprintf("Next run in %s (%s).", humanDur(t.Next.Sub(now)), nextClock(t.Next, now))
	case !systemd.IsRunning(t.Service.ActiveState):
		next = "It has no next run."
	}
	text := []string{runs}
	if next != "" {
		text = append(text, next)
	}
	info := m.runs[timerRunKey(*t)]
	switch {
	case t.Activates == "":
	case systemd.IsRunning(t.Service.ActiveState):
		s := t.Activates + " is running now"
		if !t.Service.RunStarted.IsZero() {
			s += ", for " + humanDur(now.Sub(t.Service.RunStarted))
		}
		text = append(text, s+".")
	case info == nil:
		text = append(text, "Loading…")
	case !info.stop.ok && info.stop.err == nil && t.LastRun().IsZero():
		text = append(text, t.Activates+" hasn't run yet.")
	default:
		why, _ := whyLines(timerService(*t), t.Service, info.stop, now)
		text = append(text, why...)
	}
	out = append(out, wrapLines(text, w)...)
	if info != nil {
		out = append(out, info.journalView(t.Activates, w, h-len(out))...)
	}
	return out
}

// ------------------------------------------------------------------ the services list

// nextRun is the next time a timer starts a service.
type nextRun struct {
	timer string
	at    time.Time
}

// nextRuns is the next run of each unit that a timer starts, by
// config.Service.Key.
func nextRuns(timers []systemd.Timer) map[string]nextRun {
	out := map[string]nextRun{}
	for _, t := range timers {
		key := timerService(t).Key()
		if r, ok := out[key]; !t.Next.IsZero() && (!ok || t.Next.Before(r.at)) {
			out[key] = nextRun{t.Unit, t.Next}
		}
	}
	return out
}

// runByTimer reports whether a timer starts any of these units, so their
// next run is worth looking up.
func runByTimer(status map[string]systemd.Status) bool {
	for _, st := range status {
		if slices.ContainsFunc(st.TriggeredBy, func(u string) bool { return strings.HasSuffix(u, ".timer") }) {
			return true
		}
	}
	return false
}

// waiting is the next run of a service that isn't running only because its
// timer hasn't started it yet. A service whose last run failed isn't
// waiting: the failure matters more.
func (m *Model) waiting(s config.Service) (nextRun, bool) {
	st := m.status[s.Key()]
	r, ok := m.nextRuns[s.Key()]
	return r, ok && st.ActiveState == "inactive" && st.QuickExit() != systemd.CrashQuickExit
}

// nextClock is a time to come, as short as it can be without doubt: the time
// of day within 24 hours, with the weekday within a week, and else the date.
func nextClock(t, now time.Time) string {
	switch d := t.Sub(now); {
	case d < 24*time.Hour:
		return t.Format("15:04")
	case d < 6*24*time.Hour:
		return t.Format("Mon 15:04")
	}
	return t.Format("Jan 2 15:04")
}
