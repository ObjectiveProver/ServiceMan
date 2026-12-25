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

func timersModel(t *testing.T) (*Model, []systemd.Timer) {
	t.Helper()
	fakeBins(t, map[string]string{"journalctl": "exit 0", "systemctl": "exit 0"})
	now := time.Now()
	on := func(schedule ...string) systemd.Status {
		return systemd.Status{ActiveState: "active", UnitFileState: "enabled", Schedule: schedule, Persistent: true}
	}
	ran := func(state, result string, status int) systemd.Status {
		return systemd.Status{Type: "oneshot", ActiveState: state, Result: result, ExitCode: 1, ExitStatus: status,
			RunStarted: now.Add(-20 * time.Minute), RunTime: 12 * time.Second, Changed: now.Add(-19 * time.Minute)}
	}
	m := screensModel(t)
	m.cfg.Services = append(m.cfg.Services, config.Service{Unit: "watch.service", Scope: config.User})
	return m, []systemd.Timer{
		{Scope: config.User, Unit: "watch.timer", Activates: "watch.service", Next: now.Add(5*time.Minute + 30*time.Second), Last: now.Add(-20 * time.Minute), Status: on("every 25 min"), Service: ran("inactive", "success", 0)},
		{Scope: config.System, Unit: "backup.timer", Activates: "backup.service", Next: now.Add(3*time.Hour + 30*time.Second), Last: now.Add(-20 * time.Minute), Status: on("every day at 00:00"), Service: ran("failed", "exit-code", 2)},
		{Scope: config.System, Unit: "long.timer", Activates: "long.service", Status: on(), Service: systemd.Status{ActiveState: "activating", RunStarted: now.Add(-2 * time.Minute)}},
		{Scope: config.System, Unit: "trim.timer", Activates: "trim.service", Status: systemd.Status{ActiveState: "inactive", UnitFileState: "disabled", Schedule: []string{"Mon at 00:00"}}},
	}
}

func TestTimersScreen(t *testing.T) {
	m, timers := timersModel(t)
	m.cursor = 1 // watch.service
	m.handleKey(keyCX)
	m.handleKey(runes("t"))
	if m.mode != modeTimers || !strings.Contains(ansi.Strip(m.View()), "Loading…") {
		t.Fatalf("C-x t: mode=%v", m.mode)
	}
	// A refresh that started before the screen opened has only times.
	m.Update(statusMsg{seq: m.refreshSeq, timers: timers[:1]})
	if m.timers.known {
		t.Error("took timers without their status")
	}
	timers[0], timers[1] = timers[1], timers[0]
	timers[0].Status.RandomDelay = "2h"
	m.Update(statusMsg{seq: m.refreshSeq, timers: timers, timersAll: true})
	if s := m.timers.selected(); s == nil || s.Unit != "watch.timer" {
		t.Errorf("the selected service's timer isn't selected: %+v", s)
	}
	for _, c := range []struct{ row, detail string }{
		{"watch.timer   user   in 5m 29s    20m ago      ✓ ok, 12s                 every 25 min", "Next run in 5m 29s ("},
		{"long.timer    sys    -            2m ago       ◐ running, 2m", "long.service is running now, for 2m"},
		{"trim.timer    sys    off          -            -                         Mon at 00:00", "It's off: it runs nothing until it's turned on."},
		{"backup.timer  sys    in 3h        20m ago      ✖ exited with status 2    every day at 00:00 + up", "Runs backup.service: every day at 00:00, at a random moment up to 2h later. A run missed while the computer was off is made up for."},
	} {
		unit, _, _ := strings.Cut(c.row, " ")
		for i, tm := range timers {
			if tm.Unit == unit {
				m.timers.cursor = i
			}
		}
		view := ansi.Strip(m.View())
		if !strings.Contains(view, "▸ "+c.row) || !strings.Contains(strings.Join(strings.Fields(view), " "), c.detail) { // it may wrap
			t.Errorf("%s: want %q and %q in\n%s", unit, c.row, c.detail, view)
		}
		if n := len(strings.Split(view, "\n")); n != m.h {
			t.Errorf("%s: %d lines, want %d", unit, n, m.h)
		}
	}

	// The selected timer stays selected when the order changes.
	m.timers.cursor = 1
	want := m.timers.selected().Unit
	m.setTimers([]systemd.Timer{timers[3], timers[2], timers[1], timers[0]}, nil)
	if s := m.timers.selected(); s.Unit != want {
		t.Errorf("selected %s, want %s", s.Unit, want)
	}
	m.setTimers(nil, errors.New("no bus"))
	if view := ansi.Strip(m.View()); !strings.Contains(view, "no bus") || strings.Contains(view, "There are no timers") {
		t.Errorf("an error passes for no timers:\n%s", view)
	}
	m.handleKey(runes("r"))
	if m.msg != "No timer selected" {
		t.Errorf("r without timers: %q", m.msg)
	}
	m.handleKey(runes("q"))
	if m.mode != modeList || m.timers != nil {
		t.Errorf("q: mode=%v", m.mode)
	}
}

func TestTimersKeys(t *testing.T) {
	m, timers := timersModel(t)
	timers = append(timers, systemd.Timer{Scope: config.User, Unit: "no.timer", Status: systemd.Status{UnitFileState: "masked"}})
	m.openTimers()
	m.setTimers(timers, nil)
	for _, c := range []struct {
		row  int
		key  string
		runs bool
		msg  string
	}{
		{1, "r", true, "start backup.service…"},
		{2, "r", false, "long.service is already running"},
		{1, "s", true, "turn off backup.timer…"},
		{3, "s", true, "turn on trim.timer…"},
		{4, "s", false, "no.timer is masked: systemctl unmask lets it be turned on"},
	} {
		m.timers.cursor = c.row
		if cmd := m.handleKey(runes(c.key)); (cmd != nil) != c.runs || m.msg != c.msg {
			t.Errorf("%s on %s: runs %v, %q", c.key, timers[c.row].Unit, cmd != nil, m.msg)
		}
	}
	m.timers.cursor = 1
	m.handleKey(keyEnter)
	if m.mode != modePager || m.pager.subject != "backup.service" {
		t.Fatalf("RET: mode=%v", m.mode)
	}
	m.handleKey(runes("q"))
	if m.mode != modeTimers || m.timers.cursor != 1 {
		t.Errorf("back from the journal: mode=%v", m.mode)
	}
}

// In the services list, a service that a timer starts shows its next run
// while it waits, and its state when it runs or has failed.
func TestWaitingForTimer(t *testing.T) {
	m, timers := timersModel(t)
	svc := m.cfg.Services[1]
	at := timers[0].Next
	st := systemd.Status{Type: "simple", LoadState: "loaded", ActiveState: "inactive", SubState: "dead", ExitCode: 1, SelfExit: true,
		RunTime: 200 * time.Millisecond, TriggeredBy: []string{"watch.timer"}}
	m.cursor = 1
	m.Update(statusMsg{status: map[string]systemd.Status{svc.Key(): st}, timers: timers})
	view := ansi.Strip(m.View())
	for _, want := range []string{"◷ next " + nextClock(at, time.Now()), "Timer: watch.timer, next run in 5m"} {
		if !strings.Contains(view, want) {
			t.Errorf("the list lacks %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "Probably not a service") {
		t.Errorf("a timer's service is meant to end:\n%s", view)
	}
	for _, c := range []struct{ active, sub, want string }{{"failed", "failed", "✖"}, {"activating", "start", "◐ activating/start"}} {
		st.ActiveState, st.SubState, st.ExitStatus, st.RunTime = c.active, c.sub, 1, 0
		m.status = map[string]systemd.Status{svc.Key(): st}
		if view := ansi.Strip(m.View()); strings.Contains(view, "◷") || !strings.Contains(view, c.want) {
			t.Errorf("%s:\n%s", c.active, view)
		}
	}
	if runByTimer(map[string]systemd.Status{"a": {TriggeredBy: []string{"a.socket"}}}) || !runByTimer(m.status) {
		t.Error("runByTimer is wrong about sockets or timers")
	}
}

func TestNextClock(t *testing.T) {
	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.Local)
	for d, want := range map[time.Duration]string{
		time.Hour: "19:00", 9 * time.Hour: "03:00", 57 * time.Hour: "Mon 03:00", 11*24*time.Hour + 9*time.Hour: "Jan 6 03:00",
	} {
		if got := nextClock(now.Add(d), now); got != want {
			t.Errorf("in %s: %q, want %q", d, got, want)
		}
	}
}

func TestListNav(t *testing.T) {
	for _, c := range []struct {
		k            string
		from, n, to  int
		offset, want int // the first row shown, 3 at a time
	}{
		{"ctrl+n", 0, 9, 1, 0, 0}, {"ctrl+p", 0, 9, 0, 0, 0}, {"alt+down", 0, 9, 8, 0, 6}, {"alt+up", 8, 9, 0, 6, 0},
		{"ctrl+v", 2, 9, 4, 0, 2}, {"alt+v", 1, 9, 0, 1, 0}, {"ctrl+n", 0, 0, 0, 0, 0},
	} {
		to, ok := listNav(c.k, c.from, c.n, 2)
		if !ok || to != c.to {
			t.Errorf("%s from %d of %d: %d, want %d", c.k, c.from, c.n, to, c.to)
		}
		if got := scrollTo(to, c.offset, 3, c.n); got != c.want {
			t.Errorf("%s from %d of %d: shows from %d, want %d", c.k, c.from, c.n, got, c.want)
		}
	}
	if _, ok := listNav("x", 0, 1, 1); ok {
		t.Error("x moves the cursor")
	}
}
