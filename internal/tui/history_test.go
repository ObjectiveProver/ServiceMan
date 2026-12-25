package tui

import (
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"serviceman/internal/config"
	"serviceman/internal/history"
)

func historyModel(t *testing.T, events ...history.Event) *Model {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	fakeBins(t, map[string]string{"journalctl": "exit 0", "systemctl": "exit 0"})
	m := screensModel(t)
	m.daemonState = "active"
	if err := history.Append(config.HistoryPath(), events...); err != nil {
		t.Fatal(err)
	}
	m.handleKey(keyCX)
	m.Update(m.handleKey(runes("h"))())
	return m
}

func event(ago time.Duration, unit string, k history.Kind, detail string) history.Event {
	return history.Event{At: time.Now().Add(-ago), Unit: unit, Scope: config.User, Kind: k, Detail: detail}
}

func TestHistoryScreen(t *testing.T) {
	m := historyModel(t,
		event(20*24*time.Hour, "web.service", history.Failed, "long ago"),
		event(5*time.Hour, "web.service", history.Down, "connection refused"),
		event(4*time.Hour, "web.service", history.Up, "after 1h"),
		event(3*time.Hour, "web.service", history.Failed, "exited with status 3 — bye"),
		event(1*time.Hour, "db.service", history.Started, ""),
		event(2*time.Hour, "web.service", history.Deployed, "restarted with the new binary"), // written after a later one
	)
	view := ansi.Strip(m.View())
	for _, want := range []string{"History    6 events", "db.service   started", "web.service  failed         exited with status 3 — bye", "no failures, restarts, deploys or outages.", "Journal around it (RET)"} {
		if !strings.Contains(view, want) {
			t.Errorf("the screen lacks %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "Not recording") || len(strings.Split(view, "\n")) != m.h {
		t.Errorf("the screen:\n%s", view)
	}
	m.handleKey(keyCN)
	view = ansi.Strip(m.View())
	for _, want := range []string{"2h ago: deployed, restarted with the new binary", "In the last 7 days: 1 failure, 1 deploy, 1 outage (1h in all)."} {
		if !strings.Contains(view, want) {
			t.Errorf("the screen lacks %q:\n%s", want, view)
		}
	}

	// New events don't move the selection; an unchanged file isn't read again.
	if msg := m.history.read()(); msg != nil {
		t.Errorf("read again: %+v", msg)
	}
	history.Append(config.HistoryPath(), event(0, "web.service", history.Stopped, ""))
	os.Chtimes(config.HistoryPath(), time.Now(), time.Now().Add(time.Second))
	m.Update(m.history.read()())
	if e := m.history.selected(); len(m.history.events) != 7 || e.Kind != history.Deployed {
		t.Errorf("%d events, selected %+v", len(m.history.events), e)
	}

	// RET opens the journal around the event, and comes back.
	m.handleKey(keyEnter)
	q := m.pager.journal.q
	if m.mode != modePager || len(q.Services) != 1 || q.Services[0].Unit != "web.service" || q.Until == "" {
		t.Fatalf("RET: mode=%v %+v", m.mode, q)
	}
	since, err := time.ParseInLocation(time.DateTime, q.Since, time.Local)
	if d := time.Since(since); err != nil || d < 122*time.Minute-time.Second || d > 123*time.Minute {
		t.Errorf("since %q", q.Since)
	}
	m.handleKey(runes("q"))
	if m.mode != modeHistory || m.history.selected().Kind != history.Deployed {
		t.Errorf("back: mode=%v", m.mode)
	}
	if j := journalAround(event(0, "a.service", history.Started, ""), time.Now()); !j.q.Live() {
		t.Error("the journal of something that just happened isn't live")
	}
}

func TestHistoryFilter(t *testing.T) {
	m := historyModel(t, event(3*time.Hour, "web.service", history.Failed, "x"), event(2*time.Hour, "db.service", history.Failed, "y"), event(time.Hour, "db.service", history.Started, ""))
	m.handleKey(tea.KeyMsg{Type: tea.KeyCtrlS})
	m.handleKey(runes("db failed"))
	m.handleKey(keyEnter)
	if view := ansi.Strip(m.View()); len(m.history.rows()) != 1 || !strings.Contains(view, "Filter: db failed") {
		t.Errorf("filtered:\n%s", view)
	}
	m.handleKey(tea.KeyMsg{Type: tea.KeyCtrlS})
	m.handleKey(runes(" zzz"))
	if view := ansi.Strip(m.View()); !strings.Contains(view, "Nothing matches the filter") {
		t.Errorf("no match:\n%s", view)
	}
	m.handleKey(keyCG)
	if m.history.filter != "db failed" {
		t.Errorf("C-g while typing left the filter %q", m.history.filter)
	}
	m.handleKey(keyCG)
	if m.history == nil || len(m.history.rows()) != 3 {
		t.Error("C-g doesn't clear the filter")
	}
	m.handleKey(keyCG)
	if m.mode != modeList || m.history != nil {
		t.Errorf("C-g: mode=%v", m.mode)
	}
}

func TestHistoryEmpty(t *testing.T) {
	m := historyModel(t)
	m.daemonState = "not installed"
	if view := ansi.Strip(m.View()); !strings.Contains(view, "Nothing recorded yet.") || !strings.Contains(view, "Not recording: the daemon is not installed") {
		t.Errorf("empty:\n%s", view)
	}
	m.handleKey(keyEnter)
	if m.msg != "Nothing selected" || m.mode != modeHistory {
		t.Errorf("RET: %q", m.msg)
	}
}
