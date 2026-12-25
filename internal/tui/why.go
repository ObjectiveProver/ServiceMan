package tui

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"serviceman/internal/config"
	"serviceman/internal/systemd"
)

// answerMsg is a command's answer: text to read in the echo area, bad when
// it's about something wrong.
type answerMsg struct {
	lines []string
	bad   bool
}

// maxAnswerLines is how tall the echo area gets for an answer.
const maxAnswerLines = 8

// setAnswer shows an answer. Unlike other messages it takes several lines if
// it needs them, and stays until the next key.
func (m *Model) setAnswer(a answerMsg) {
	m.setMsg("%s", strings.Join(a.lines, "\n"))
	m.msgErr, m.msgKeep = a.bad, true
}

// answerView is the echo area with an answer or an error in it: the first
// line, which says the main thing, in red when it's bad.
func (m *Model) answerView() string {
	var out []string
	for i, l := range strings.Split(m.msg, "\n") {
		st := sDim
		if i == 0 && m.msgErr {
			st = sRed
		}
		for _, s := range strings.Split(ansi.Wrap(l, max(10, m.w-2*len(gutter)), ""), "\n") {
			out = append(out, gutter+st.Render(s))
		}
	}
	if len(out) > maxAnswerLines {
		n := len(out) - (maxAnswerLines - 1)
		out = append(out[:maxAnswerLines-1], gutter+sDim.Render(fmt.Sprintf("… and %d more lines", n)))
	}
	return strings.Join(out, "\n")
}

// ------------------------------------------------------------------ why it stopped

// whyStopped answers M-x "Why did it stop".
func (m *Model) whyStopped(svc config.Service) tea.Cmd {
	st := m.status[svc.Key()]
	m.setMsg("Looking up why %s stopped…", svc.Unit)
	return func() tea.Msg {
		lines, bad := whyLines(svc, st, findStop(svc, st), time.Now())
		return answerMsg{lines, bad}
	}
}

// journalHidden says why the system journal gave less than it could.
const journalHidden = "The system journal may say more, but only members of the systemd-journal group can read it."

// foundStop is what systemd.LastStop returned.
type foundStop struct {
	stop       systemd.Stop
	ok, hidden bool
	err        error
}

func findStop(svc config.Service, st systemd.Status) (f foundStop) {
	f.stop, f.ok, f.hidden, f.err = systemd.LastStop(svc.Scope, svc.Unit, st)
	return f
}

// whyLines tells how svc's last run ended; st is its status now. bad is true
// when it failed.
func whyLines(svc config.Service, st systemd.Status, f foundStop, now time.Time) (lines []string, bad bool) {
	switch {
	case f.ok:
		lines, bad = explainStop(svc.Unit, f.stop, st, now), f.stop.Result != "" || f.stop.Skipped
	case f.err != nil:
		return []string{fmt.Sprintf("Can't read the journal: %v", f.err)}, true
	case st.LoadState == "not-found":
		return []string{"systemd has no unit called " + svc.Unit + "."}, true
	case st.LoadState != "" && st.LoadState != "loaded" && st.LoadState != "masked":
		return []string{fmt.Sprintf("systemd can't use %s's unit file (M-x \"Check unit file\" says why).", svc.Unit)}, true
	case systemd.IsRunning(st.ActiveState):
		lines = []string{fmt.Sprintf("%s is running, and the journal doesn't show it stopping before.", svc.Unit)}
	default:
		lines = []string{fmt.Sprintf("%s isn't running, and the journal doesn't show that it ever was.", svc.Unit)}
	}
	if f.hidden && f.stop.LastLine == "" {
		lines = append(lines, journalHidden)
	}
	return lines, bad
}

// explainStop tells how a run of unit ended and what happened since, in
// sentences. st is the unit's status now.
func explainStop(unit string, s systemd.Stop, st systemd.Status, now time.Time) []string {
	when := ""
	if !s.At.IsZero() {
		when = fmt.Sprintf(" %s ago (%s)", humanDur(now.Sub(s.At)), clock(s.At, now))
	}
	what, why := "stopped", ": "+s.Cause()
	switch {
	case s.Skipped:
		what = "wasn't started"
	case s.FailedToRun(), s.NeverUp && st.Type != "oneshot": // a oneshot is starting for as long as it runs
		what = "failed to start"
		if s.Detail != "" {
			why = ": " + strings.TrimSuffix(s.Detail, ".")
		}
	default:
		if d := s.RanFor(); d > 0 {
			when += ", " + runDur(d) + " after starting"
		}
		if (st.Type == "oneshot" || len(st.TriggeredBy) > 0) && s.Result == "" && !s.Asked && !s.Lost {
			what, why = "finished", ", without an error"
		} else if s.NeverUp {
			what = "failed"
		}
	}
	out := []string{fmt.Sprintf("%s %s%s%s.", unit, what, when, why)}
	if s.LastLine != "" {
		out = append(out, "Its last line: "+s.LastLine)
	}
	switch {
	case strings.HasPrefix(st.SubState, "auto-restart"):
		out = append(out, fmt.Sprintf("systemd keeps restarting it (%s so far).", times(st.NRestarts)))
	case systemd.IsRunning(st.ActiveState) && !st.Since.IsZero():
		out = append(out, "It's running again, for "+humanDur(now.Sub(st.Since))+".")
	case s.GaveUp:
		out = append(out, fmt.Sprintf("systemd restarted it %s, then gave up.", times(s.Restarts)))
	}
	return out
}

func times(n int) string {
	if n == 1 {
		return "once"
	}
	return fmt.Sprintf("%d times", n)
}

// clock is t's time of day, with the date when it isn't today.
func clock(t, now time.Time) string {
	if t.Format(time.DateOnly) == now.Format(time.DateOnly) {
		return t.Format("15:04")
	}
	return t.Format("Jan 2 15:04")
}

// ------------------------------------------------------------------ failed state, unit file

// resetFailed answers M-x "Reset failed", and d in Problems.
func (m *Model) resetFailed(svc config.Service) tea.Cmd {
	q, i := systemd.ActionCmds(svc.Scope, "reset-failed", svc.Unit)
	return m.runSystemctl(q, i, "reset-failed "+svc.Unit)
}

// unitFileLine is the "<path>:<line>: " that starts a complaint about a unit file.
var unitFileLine = regexp.MustCompile(`^/.*/([^/:]+):(\d+): `)

// checkUnit answers M-x "Check unit file".
func (m *Model) checkUnit(svc config.Service) tea.Cmd {
	m.setMsg("Checking %s…", svc.Unit)
	return func() tea.Msg {
		problems, err := systemd.Verify(svc.Scope, svc.Unit)
		switch {
		case err != nil:
			return answerMsg{[]string{fmt.Sprintf("Can't check %s: %v", svc.Unit, err)}, true}
		case len(problems) == 0:
			return answerMsg{lines: []string{"No problems found in the unit file of " + svc.Unit + "."}}
		}
		lines := []string{fmt.Sprintf("%s has 1 problem:", svc.Unit)}
		if n := len(problems); n > 1 {
			lines[0] = fmt.Sprintf("%s has %d problems:", svc.Unit, n)
		}
		for _, p := range problems {
			lines = append(lines, unitFileLine.ReplaceAllString(strings.TrimPrefix(p, svc.Unit+": "), "$1 line $2: "))
		}
		return answerMsg{lines, true}
	}
}
