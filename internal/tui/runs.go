package tui

import (
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"serviceman/internal/config"
	"serviceman/internal/systemd"
)

// runInfo is what the journal says about a run of a unit, for the lower part
// of Problems and Timers.
type runInfo struct {
	stop foundStop
	log  []systemd.LogLine
}

type runInfoMsg struct {
	key  string
	info *runInfo
}

// runLogLines is how many journal lines are read for a run; the screens show
// the last ones that fit.
const runLogLines = 40

// runInfoCmd reads the journal about svc's last run into m.runs[key], once
// per key; it's nil there meanwhile. st is svc's status.
func (m *Model) runInfoCmd(key string, svc config.Service, st systemd.Status) tea.Cmd {
	if _, asked := m.runs[key]; asked || m.runs == nil {
		return nil
	}
	m.runs[key] = nil
	return func() tea.Msg {
		info := &runInfo{stop: findStop(svc, st)}
		info.log, _ = systemd.Tail(svc.Scope, svc.Unit, runLogLines)
		return runInfoMsg{key, info}
	}
}

// wrapLines is text as wide as the screen, inset by the gutter.
func wrapLines(text []string, w int) []string {
	var out []string
	for _, l := range text {
		for _, s := range strings.Split(ansi.Wrap(l, max(10, w-2*len(gutter)), ""), "\n") {
			out = append(out, gutter+s)
		}
	}
	return out
}

// journalView is the end of unit's journal under a heading, in h lines at
// most (none when they aren't enough). systemd's own messages are dim.
func (r *runInfo) journalView(unit string, w, h int) []string {
	room := h - 2 // a blank line and the heading
	if len(r.log) == 0 || room < 1 {
		return nil
	}
	out := []string{"", gutter + sHeader.Render("JOURNAL")}
	now := time.Now()
	for _, l := range r.log[max(0, len(r.log)-room):] {
		at := l.Time.Format("15:04:05")
		if l.Time.Format(time.DateOnly) != now.Format(time.DateOnly) {
			at = l.Time.Format("Jan 2 15:04:05")
		}
		text := strings.ReplaceAll(ansi.Strip(l.Text), "\t", "    ")
		text, _, _ = strings.Cut(text, "\n")
		if l.Systemd {
			text = sDim.Render(strings.TrimPrefix(text, unit+": "))
		}
		out = append(out, trunc(gutter+sDim.Render(at)+colGap+text, w))
	}
	return out
}

// unitTitle is a unit's name and description, as the lower part of a screen
// starts.
func unitTitle(unit, desc string, w int) string {
	t := gutter + sBold.Render(unit)
	if desc != "" && desc != unit {
		t += sDim.Render(" — ") + sDesc.Render(desc)
	}
	return trunc(t, w)
}

// listNav is where the usual keys take the cursor in a list of n rows, page
// at a time for C-v and M-v. ok is false for other keys.
func listNav(k string, cursor, n, page int) (to int, ok bool) {
	page = max(1, page)
	switch k {
	case "ctrl+n", "n", "down":
		cursor++
	case "ctrl+p", "p", "up":
		cursor--
	case "ctrl+v", "pgdown":
		cursor += page
	case "alt+v", "pgup":
		cursor -= page
	case "alt+up", "alt+<", "home":
		cursor = 0
	case "alt+down", "alt+>", "end":
		cursor = n - 1
	default:
		return cursor, false
	}
	return max(0, min(cursor, n-1)), true
}

// scrollTo is the first of n rows to show, h at a time, so that the cursor's
// is among them.
func scrollTo(cursor, offset, h, n int) int {
	offset = max(cursor-h+1, min(offset, cursor))
	return max(0, min(offset, n-h))
}
