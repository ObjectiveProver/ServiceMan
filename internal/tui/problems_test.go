package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"serviceman/internal/config"
	"serviceman/internal/systemd"
)

func failedUnit(name string, scope config.Scope, ago time.Duration) systemd.Failed {
	return systemd.Failed{Scope: scope, Status: systemd.Status{Unit: name, Description: "The " + name, ActiveState: "failed",
		Result: "exit-code", ExitCode: 1, ExitStatus: 3, Changed: time.Now().Add(-ago)}}
}

func problemsModel(t *testing.T) *Model {
	t.Helper()
	fakeBins(t, map[string]string{
		"journalctl": `case "$*" in *a.service*) echo '{"MESSAGE":"disk is full","__REALTIME_TIMESTAMP":"1798229141000000"}';; esac`,
		"systemctl":  "exit 0",
	})
	m := screensModel(t)
	m.setFailed([]systemd.Failed{failedUnit("a.service", config.User, time.Minute), failedUnit("b.mount", config.System, time.Hour)}, nil)
	return m
}

// The services list says how many units have failed, only when some have.
func TestFailedNote(t *testing.T) {
	m := problemsModel(t)
	if top := strings.Split(ansi.Strip(m.View()), "\n")[0]; !strings.Contains(top, "2 failed (C-x p)") {
		t.Errorf("top bar %q", top)
	}
	m.setFailed(nil, nil)
	if view := ansi.Strip(m.View()); strings.Contains(view, "failed") {
		t.Errorf("a note without failures:\n%s", view)
	}
}

func TestProblemsScreen(t *testing.T) {
	m := problemsModel(t)
	m.handleKey(keyCX)
	m.handleKey(runes("p"))
	if m.mode != modeProblems {
		t.Fatalf("C-x p: mode=%v msg=%q", m.mode, m.msg)
	}
	if view := ansi.Strip(m.View()); !strings.Contains(view, "Loading…") {
		t.Errorf("no sign that the journal is being read:\n%s", view)
	}
	key := problemKey(m.failed[0])
	delete(m.problems.info, key)
	m.Update(m.problemInfoCmd()())
	view := ansi.Strip(m.View())
	for _, want := range []string{"Problems    2 failed units", "▸ a.service  user   1m ago       exited with status 3", "  b.mount    sys    1h ago ",
		"  a.service — The a.service", "  a.service stopped 1m ago", "JOURNAL", "disk is full", "Reset failed (d)"} {
		if !strings.Contains(view, want) {
			t.Errorf("the screen lacks %q:\n%s", want, view)
		}
	}
	if len(strings.Split(view, "\n")) != m.h {
		t.Errorf("%d lines, want %d", len(strings.Split(view, "\n")), m.h)
	}
	if cmd := m.problemInfoCmd(); cmd != nil {
		t.Error("the same failure's journal is read twice")
	}

	// A refresh keeps the selected unit selected; without it, the next one is.
	m.handleKey(keyCN)
	m.setFailed([]systemd.Failed{failedUnit("new.service", config.User, 0), m.failed[0], m.failed[1]}, nil)
	if f := m.selectedProblem(); f == nil || f.Unit != "b.mount" {
		t.Errorf("after a refresh: %+v", f)
	}
	m.setFailed(m.failed[:2], nil)
	if f := m.selectedProblem(); f == nil || f.Unit != "a.service" {
		t.Errorf("after the selected unit left: %+v", f)
	}
	m.setFailed(nil, nil)
	if view := ansi.Strip(m.View()); !strings.Contains(view, "Nothing has failed.") || m.selectedProblem() != nil {
		t.Errorf("no failures:\n%s", view)
	}
	m.handleKey(runes("d"))
	if m.msg != "No unit selected" {
		t.Errorf("d without failures: %q", m.msg)
	}
	m.setFailed(nil, errors.New("no bus"))
	if view := ansi.Strip(m.View()); strings.Contains(view, "Nothing has failed.") || !strings.Contains(view, "no bus") {
		t.Errorf("an error passes for no failures:\n%s", view)
	}
	m.handleKey(runes("q"))
	if m.mode != modeList || m.problems != nil {
		t.Errorf("q: mode=%v", m.mode)
	}
}

// Keys act on the selected failed unit, and the viewers come back here.
func TestProblemsKeys(t *testing.T) {
	m := problemsModel(t)
	m.openProblems()
	m.handleKey(keyCN)
	for k, want := range map[string]string{"r": "restart b.mount…", "d": "reset-failed b.mount…"} {
		if cmd := m.handleKey(runes(k)); cmd == nil || m.msg != want {
			t.Errorf("%s: %q, want %q", k, m.msg, want)
		}
	}
	m.handleKey(keyEnter)
	if m.mode != modePager || m.pager.title != "Journal" || m.pager.subject != "b.mount" {
		t.Fatalf("RET: mode=%v", m.mode)
	}
	// The C-x menu is about the list's service, which isn't the one shown.
	m.handleKey(keyCX)
	if m.screensOpen() {
		t.Error("the C-x menu opened over a journal of Problems")
	}
	m.handleKey(keyCG)
	m.handleKey(runes("q"))
	if m.mode != modeProblems || m.pager != nil || m.selectedProblem().Unit != "b.mount" {
		t.Errorf("back from the journal: mode=%v", m.mode)
	}
	m.handleKey(runes("i"))
	if m.mode != modePager || m.pager.title != "Status" || m.pager.back != modeProblems {
		t.Errorf("i: mode=%v", m.mode)
	}
}
