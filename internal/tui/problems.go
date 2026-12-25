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
}

func problemService(f systemd.Failed) config.Service {
	return config.Service{Unit: f.Unit, Scope: f.Scope}
}

// problemKey tells one failure of a unit from the next.
func problemKey(f systemd.Failed) string {
	return fmt.Sprintf("%s@%d", problemService(f).Key(), f.Changed.Unix())
}

func (m *Model) openProblems() tea.Cmd {
	m.problems, m.runs, m.mode = &problems{}, map[string]*runInfo{}, modeProblems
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
	return m.runInfoCmd(problemKey(*f), problemService(*f), f.Status)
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
	k := msg.String()
	if c, ok := listNav(k, p.cursor, len(m.failed), p.listH-1); ok {
		p.cursor = c
		return m.problemInfoCmd()
	}
	switch k {
	case "q", "ctrl+g", "esc":
		m.problems, m.mode = nil, modeList
		return m.refreshCmd()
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
		return nil
	}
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
	p.offset = scrollTo(p.cursor, p.offset, p.listH, n)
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
	out := []string{rule(w), unitTitle(f.Unit, f.Description, w)}
	info := m.runs[problemKey(*f)]
	if info == nil {
		return append(out, gutter+sDim.Render("Loading…"))
	}
	why, _ := whyLines(problemService(*f), f.Status, info.stop, time.Now())
	out = append(out, wrapLines(why, w)...)
	return append(out, info.journalView(f.Unit, w, h-len(out))...)
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}
