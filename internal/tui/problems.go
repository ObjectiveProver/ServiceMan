package tui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"serviceman/internal/config"
	"serviceman/internal/systemd"
)

// problems is the Problems screen (C-x p): every unit that has failed,
// tracked or not, and why the selected one did. The units are m.failed,
// which each status refresh brings.
type problems struct {
	cursor, offset int
	listH          int
	// info is what the journal says about the failures looked at so far, by
	// problemKey; nil while it's being read.
	info map[string]*problemInfo
}

type problemInfo struct {
	stop foundStop
	log  []systemd.LogLine
}

type problemInfoMsg struct {
	key  string
	info *problemInfo
}

// problemLogLines is how many journal lines are read for a failure; the
// screen shows the last ones that fit.
const problemLogLines = 40

func problemService(f systemd.Failed) config.Service {
	return config.Service{Unit: f.Unit, Scope: f.Scope}
}

// problemKey tells one failure of a unit from the next.
func problemKey(f systemd.Failed) string {
	return fmt.Sprintf("%s@%d", problemService(f).Key(), f.Changed.Unix())
}

func (m *Model) openProblems() tea.Cmd {
	m.problems, m.mode = &problems{info: map[string]*problemInfo{}}, modeProblems
	return tea.Batch(m.refreshCmd(), m.problemInfoCmd())
}

// selectedProblem is the failed unit under the cursor, or nil.
func (m *Model) selectedProblem() *systemd.Failed {
	if p := m.problems; p != nil && p.cursor >= 0 && p.cursor < len(m.failed) {
		return &m.failed[p.cursor]
	}
	return nil
}

// problemInfoCmd reads the journal of the selected failure, once.
func (m *Model) problemInfoCmd() tea.Cmd {
	f := m.selectedProblem()
	if f == nil {
		return nil
	}
	key, svc, st := problemKey(*f), problemService(*f), f.Status
	if _, asked := m.problems.info[key]; asked {
		return nil
	}
	m.problems.info[key] = nil
	return func() tea.Msg {
		info := &problemInfo{stop: findStop(svc, st)}
		info.log, _ = systemd.Tail(svc.Scope, svc.Unit, problemLogLines)
		return problemInfoMsg{key, info}
	}
}

// setFailed takes a new list of failed units. The selected one stays
// selected; when it's gone, the next one is.
func (m *Model) setFailed(failed []systemd.Failed, err error) tea.Cmd {
	sel := m.selectedProblem()
	m.failed, m.failedErr, m.failedKnown = failed, err, true
	if m.problems == nil {
		return nil
	}
	p := m.problems
	p.cursor = max(0, min(p.cursor, len(failed)-1))
	for i := range failed {
		if sel != nil && problemService(failed[i]) == problemService(*sel) {
			p.cursor = i
		}
	}
	return m.problemInfoCmd()
}

func (p *problems) key(m *Model, msg tea.KeyMsg) tea.Cmd {
	last := len(m.failed) - 1
	page := max(1, p.listH-1)
	k := msg.String()
	switch k {
	case "q", "ctrl+g", "esc":
		m.problems, m.mode = nil, modeList
		return m.refreshCmd()
	case "ctrl+n", "n", "down":
		p.cursor++
	case "ctrl+p", "p", "up":
		p.cursor--
	case "ctrl+v", "pgdown":
		p.cursor += page
	case "alt+v", "pgup":
		p.cursor -= page
	case "alt+up", "alt+<", "home":
		p.cursor = 0
	case "alt+down", "alt+>", "end":
		p.cursor = last
	case "g":
		m.setMsg("Refreshed")
		return m.refreshCmd()
	case "enter", "i", "r", "d", "ctrl+k":
		f := m.selectedProblem()
		if f == nil {
			m.setErr("No unit selected")
			return nil
		}
		svc := problemService(*f)
		switch k {
		case "r":
			q, i := systemd.ActionCmds(svc.Scope, "restart", svc.Unit)
			return m.runSystemctl(q, i, "restart "+svc.Unit)
		case "d", "ctrl+k":
			return m.resetFailed(svc)
		}
		var cmd tea.Cmd
		if k == "enter" {
			cmd = m.startLogStream(svc)
		} else {
			cmd = m.showStatus(svc)
		}
		m.pager.back = modeProblems
		return cmd
	default:
		m.setErr("%s is undefined in Problems (q to go back)", emacsKey(k))
	}
	p.cursor = max(0, min(p.cursor, last))
	return m.problemInfoCmd()
}

func (p *problems) view(m *Model, w, h int) string {
	n := len(m.failed)
	var left []string
	if n > 0 {
		left = append(left, sRed.Render(plural(n, "failed unit")))
	}
	if m.failedErr != nil {
		left = append(left, sRed.Render(trunc(m.failedErr.Error(), w/2)))
	}
	var b strings.Builder
	b.WriteString(topBar(w, "Problems", left, "") + "\n")
	if n == 0 {
		switch {
		case !m.failedKnown:
			b.WriteString(gutter + sDim.Render("Loading…"))
		case m.failedErr == nil:
			b.WriteString(gutter + sGreen.Render("Nothing has failed."))
		}
		return b.String()
	}

	const agoW = 11
	unitW := len("UNIT")
	for _, f := range m.failed {
		unitW = max(unitW, ansi.StringWidth(f.Unit))
	}
	unitW = min(unitW, max(12, w*2/5))
	b.WriteString(sHeader.Render(gutter+pad("UNIT", unitW)+colGap+pad("SCOPE", 5)+colGap+pad("FAILED", agoW)+colGap+"WHY") + "\n")

	// The list gets up to a third of the screen, the selected failure the rest.
	h -= 3 // title, separator, column header
	p.listH = max(1, min(n, max(3, h/3)))
	if p.cursor < p.offset {
		p.offset = p.cursor
	}
	if p.cursor >= p.offset+p.listH {
		p.offset = p.cursor - p.listH + 1
	}
	p.offset = max(0, min(p.offset, n-p.listH))
	now := time.Now()
	for i := p.offset; i < p.offset+p.listH; i++ {
		f := m.failed[i]
		unit := pad(f.Unit, unitW)
		if i == p.cursor {
			unit = sHighlight.Render(unit)
		}
		ago := "-"
		if !f.Changed.IsZero() {
			ago = humanDur(now.Sub(f.Changed)) + " ago"
		}
		line := cursorMark(i == p.cursor) + unit + colGap + pad(scopeLabel(f.Scope), 5) + colGap + pad(ago, agoW) + colGap + sRed.Render(f.Stop().Cause())
		b.WriteString(trunc(line, w) + "\n")
	}
	b.WriteString(strings.Join(m.problemDetail(w, h-p.listH), "\n"))
	return b.String()
}

// problemDetail is the lower part of the screen, h lines at most: how the
// selected unit failed, and the end of its journal.
func (m *Model) problemDetail(w, h int) []string {
	f := m.selectedProblem()
	if f == nil {
		return nil
	}
	title := gutter + sBold.Render(f.Unit)
	if f.Description != "" && f.Description != f.Unit {
		title += sDim.Render(" — ") + sDesc.Render(f.Description)
	}
	out := []string{rule(w), trunc(title, w)}
	info := m.problems.info[problemKey(*f)]
	if info == nil {
		return append(out, gutter+sDim.Render("Loading…"))
	}
	now := time.Now()
	why, _ := whyLines(problemService(*f), f.Status, info.stop, now)
	for _, l := range why {
		for _, s := range strings.Split(ansi.Wrap(l, max(10, w-2*len(gutter)), ""), "\n") {
			out = append(out, gutter+s)
		}
	}
	room := h - len(out) - 2 // a blank line and the heading
	if len(info.log) == 0 || room < 1 {
		return out
	}
	out = append(out, "", gutter+sHeader.Render("JOURNAL"))
	log := info.log[max(0, len(info.log)-room):]
	for _, l := range log {
		at := l.Time.Format("15:04:05")
		if l.Time.Format(time.DateOnly) != now.Format(time.DateOnly) {
			at = l.Time.Format("Jan 2 15:04:05")
		}
		text := strings.ReplaceAll(ansi.Strip(l.Text), "\t", "    ")
		text, _, _ = strings.Cut(text, "\n")
		if l.Systemd {
			text = sDim.Render(strings.TrimPrefix(text, f.Unit+": "))
		}
		out = append(out, trunc(gutter+sDim.Render(at)+colGap+text, w))
	}
	return out
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}
