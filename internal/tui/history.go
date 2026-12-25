package tui

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"serviceman/internal/config"
	"serviceman/internal/history"
	"serviceman/internal/systemd"
)

// historyList is the History screen (C-x h): what the daemon wrote down about
// the services, the latest first. The file is read again when it changes.
type historyList struct {
	events         []history.Event
	err            error
	known          bool // the file has been read
	changed        time.Time
	filter         string
	cursor, offset int
	listH          int
}

type historyMsg struct {
	list    *historyList
	events  []history.Event
	err     error
	changed time.Time
}

func (m *Model) openHistory() tea.Cmd {
	m.history, m.mode = &historyList{}, modeHistory
	return m.history.read()
}

// read reads the file if it's newer than what is shown.
func (p *historyList) read() tea.Cmd {
	known, shown := p.known, p.changed
	return func() tea.Msg {
		path := config.HistoryPath()
		var changed time.Time
		if fi, err := os.Stat(path); err == nil {
			changed = fi.ModTime()
		}
		if known && changed.Equal(shown) {
			return nil
		}
		events, err := history.Load(path)
		slices.SortStableFunc(events, func(a, b history.Event) int { return a.At.Compare(b.At) })
		slices.Reverse(events)
		return historyMsg{p, events, err, changed}
	}
}

func (p *historyList) set(msg historyMsg) {
	sel := p.selected()
	p.events, p.err, p.changed, p.known = msg.events, msg.err, msg.changed, true
	rows := p.rows()
	p.cursor = max(0, min(p.cursor, len(rows)-1))
	if sel != nil {
		same := func(e history.Event) bool { return e.At.Equal(sel.At) && e.Key() == sel.Key() && e.Kind == sel.Kind }
		if i := slices.IndexFunc(rows, same); i >= 0 {
			p.cursor = i
		}
	}
}

// rows are the events that match the filter.
func (p *historyList) rows() []history.Event {
	if p.filter == "" {
		return p.events
	}
	var out []history.Event
	for _, e := range p.events {
		if matchAll(p.filter, e.Unit+" "+string(e.Kind)+" "+e.Detail+" "+e.At.Format("Jan 2 15:04 2006-01-02")) {
			out = append(out, e)
		}
	}
	return out
}

func (p *historyList) selected() *history.Event {
	rows := p.rows()
	if p.cursor < 0 || p.cursor >= len(rows) {
		return nil
	}
	return &rows[p.cursor]
}

func (p *historyList) key(m *Model, msg tea.KeyMsg) tea.Cmd {
	k := msg.String()
	if c, ok := listNav(k, p.cursor, len(p.rows()), p.listH-1); ok {
		p.cursor = c
		return nil
	}
	switch k {
	case "ctrl+s":
		old := p.filter
		set := func(v string) { p.filter, p.cursor = v, 0 }
		pr := newPrompt("Filter: ", p.filter)
		pr.onChange = func(m *Model, v string) { set(v) }
		pr.onSubmit = func(m *Model, v string) tea.Cmd { set(strings.TrimSpace(v)); return nil }
		pr.onCancel = func(m *Model) { set(old) }
		m.prompt = pr
	case "ctrl+g", "esc":
		if p.filter != "" { // like the services list: C-g clears the filter first
			p.filter, p.cursor = "", 0
			m.setMsg("Filter cleared")
			return nil
		}
		fallthrough
	case "q":
		m.history, m.mode = nil, modeList
		return m.refreshCmd()
	case "g":
		m.setMsg("Refreshed")
		return tea.Batch(m.refreshCmd(), p.read())
	case "enter":
		e := p.selected()
		if e == nil {
			m.setErr("Nothing selected")
			return nil
		}
		cmd := m.openJournal(journalAround(*e, time.Now()))
		m.pager.back = modeHistory
		return cmd
	default:
		m.setErr("%s is undefined in History (q to go back)", emacsKey(k))
	}
	return nil
}

// journalAround is the service's journal from two minutes before an event to
// two minutes after it.
func journalAround(e history.Event, now time.Time) journal {
	const d = 2 * time.Minute
	span := e.At.Add(-d).Format(time.DateTime)
	if to := e.At.Add(d); to.Before(now) {
		span += ".." + to.Format(time.DateTime)
	}
	j := journal{words: e.Unit, time: span, q: systemd.LogQuery{Services: []config.Service{{Unit: e.Unit, Scope: e.Scope}}}}
	j.q.Since, j.q.Until = systemd.ParseTimeRange(span)
	return j
}

func kindStyle(k history.Kind) string {
	switch k {
	case history.Failed, history.DeployFailed, history.Down:
		return sRed.Render(string(k))
	case history.Started, history.Up, history.Recovered:
		return sGreen.Render(string(k))
	case history.Deployed:
		return sKey.Render(string(k))
	}
	return string(k)
}

func (p *historyList) view(m *Model, w, h int) string {
	rows := p.rows()
	n := len(rows)
	var left []string
	if p.known && p.err == nil {
		left = append(left, sDim.Render(plural(len(p.events), "event")))
	}
	if p.filter != "" {
		left = append(left, sDim.Render("Filter: ")+sKey.Render(p.filter))
	}
	if p.err != nil {
		left = append(left, sRed.Render(trunc(p.err.Error(), w/2)))
	}
	right := ""
	if m.daemonState != "" && m.daemonState != "active" {
		right = sYellow.Render("Not recording: the daemon is " + m.daemonState)
	}
	var b strings.Builder
	b.WriteString(topBar(w, "History", left, right) + "\n")
	if n == 0 {
		switch {
		case !p.known:
			b.WriteString(gutter + sDim.Render("Loading…"))
		case p.filter != "":
			b.WriteString(gutter + sDim.Render("Nothing matches the filter (C-g clears it)."))
		case p.err == nil:
			b.WriteString(strings.Join(wrapLines([]string{"Nothing recorded yet. While the ServiceMan daemon is on (D in the services list), it writes down when the tracked services start, stop, fail, are deployed, and stop answering at their health URL."}, w), "\n"))
		}
		return b.String()
	}

	const whenW, kindW = 12, 13
	unitW := len("SERVICE")
	for _, e := range rows {
		unitW = max(unitW, ansi.StringWidth(e.Unit))
	}
	unitW = min(unitW, max(12, w/3))
	b.WriteString(sHeader.Render(gutter+pad("WHEN", whenW)+colGap+pad("SERVICE", unitW)+colGap+pad("WHAT", kindW)+colGap+"DETAIL") + "\n")

	now := time.Now()
	detail := p.detail(w, now)
	h -= 3 // title, separator, column header
	p.listH = max(1, min(n, h-len(detail)))
	p.offset = scrollTo(p.cursor, p.offset, p.listH, n)
	for i := p.offset; i < p.offset+p.listH; i++ {
		e := rows[i]
		unit := pad(e.Unit, unitW)
		if i == p.cursor {
			unit = sHighlight.Render(unit)
		}
		b.WriteString(trunc(cursorMark(i == p.cursor)+pad(e.At.Format("Jan _2 15:04"), whenW)+colGap+unit+colGap+
			pad(kindStyle(e.Kind), kindW)+colGap+sDim.Render(e.Detail), w) + "\n")
	}
	b.WriteString(strings.Join(detail, "\n"))
	return b.String()
}

// detail is the lower part of the screen: the selected event in full, and
// its service's last days.
func (p *historyList) detail(w int, now time.Time) []string {
	e := p.selected()
	if e == nil {
		return nil
	}
	what := fmt.Sprintf("%s, %s ago: %s", e.At.Format("Mon Jan 2 15:04:05"), humanDur(now.Sub(e.At)), e.Kind)
	if e.Detail != "" {
		what += ", " + e.Detail
	}
	out := append([]string{rule(w), unitTitle(e.Unit, "", w)}, wrapLines([]string{what}, w)...)
	return append(out, wrapLines([]string{summary(p.events, e.Key(), now)}, w)...)
}

// summary counts what happened to a service in the last week. The events are
// the latest first.
func summary(events []history.Event, key string, now time.Time) string {
	from := now.AddDate(0, 0, -7)
	when := "In the last 7 days: "
	if last := events[len(events)-1].At; last.After(from) {
		when = "Since " + clock(last, now) + ": "
	}
	n := map[history.Kind]int{}
	var out time.Duration // of outages
	upAt := now
	for _, e := range events {
		if e.Key() != key || e.At.Before(from) {
			continue
		}
		n[e.Kind]++
		switch e.Kind {
		case history.Up:
			upAt = e.At
		case history.Down:
			out += upAt.Sub(e.At)
			upAt = now
		}
	}
	var parts []string
	count := func(k history.Kind, what string) {
		if n[k] > 0 {
			parts = append(parts, plural(n[k], what))
		}
	}
	count(history.Failed, "failure")
	count(history.Restarted, "restart")
	count(history.Deployed, "deploy")
	count(history.DeployFailed, "failed deploy")
	count(history.Down, "outage")
	if out > 0 {
		parts[len(parts)-1] += " (" + humanDur(out) + " in all)"
	}
	if len(parts) == 0 {
		return when + "no failures, restarts, deploys or outages."
	}
	return when + strings.Join(parts, ", ") + "."
}
