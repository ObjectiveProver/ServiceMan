package daemon

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"serviceman/internal/config"
	"serviceman/internal/health"
	"serviceman/internal/history"
	"serviceman/internal/systemd"
	"serviceman/internal/watcher"
)

var recSvc = config.Service{Unit: "web.service", Scope: config.User, URL: "http://x"}

// recTest plays a service's life to a recorder. Times are seconds after t0.
type recTest struct {
	t    *testing.T
	r    *recorder
	t0   time.Time
	st   systemd.Status
	stop systemd.Stop // the last one in the journal
	ok   bool
}

func newRecTest(t *testing.T) *recTest {
	dir := t.TempDir()
	x := &recTest{t: t, t0: time.Unix(1798000000, 0)}
	x.r = newRecorder(filepath.Join(dir, "h.jsonl"), filepath.Join(dir, "state.json"))
	x.r.boot = x.t0.Add(-time.Hour)
	x.r.lastStop = func(config.Service, systemd.Status) (systemd.Stop, bool) { return x.stop, x.ok }
	return x
}

func (x *recTest) at(sec float64) time.Time {
	return x.t0.Add(time.Duration(sec * float64(time.Second)))
}

func (x *recTest) running(since float64, restarts int) {
	at := x.at(since).Truncate(time.Second)
	x.st = systemd.Status{ActiveState: "active", SubState: "running", MainPID: 5, RunStarted: at, Since: at, Changed: at, NRestarts: restarts, Type: "simple"}
}

func (x *recTest) ended(state, sub string, s systemd.Stop) {
	x.st.ActiveState, x.st.SubState, x.st.MainPID, x.st.Changed = state, sub, 0, s.At
	x.stop, x.ok = s, true
}

func (x *recTest) crash(from, to float64, state, sub string) {
	x.ended(state, sub, systemd.Stop{Started: x.at(from), At: x.at(to), Result: "exit-code", Code: 1, Status: 3, LastLine: "bye"})
}

// look observes the service and checks what is recorded, as "<second> <kind> <detail>".
func (x *recTest) look(sec float64, want ...string) {
	x.t.Helper()
	x.expect(x.r.observe(recSvc, x.st, x.at(sec)), want...)
}

func (x *recTest) expect(events []history.Event, want ...string) {
	x.t.Helper()
	var got []string
	for _, e := range events {
		got = append(got, strings.TrimSpace(fmt.Sprintf("%v %s %s", e.At.Sub(x.t0).Seconds(), e.Kind, e.Detail)))
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		x.t.Errorf("recorded %d: %.600q, want %q", len(got), got, want)
	}
}

func TestRecordRuns(t *testing.T) {
	x := newRecTest(t)
	x.stop, x.ok = systemd.Stop{At: x.at(-500), Result: "exit-code"}, true // before ServiceMan recorded anything
	x.running(0, 0)
	x.look(100, "0 started")
	x.look(105)

	// It crashes, and systemd starts it again.
	x.crash(0, 200.5, "activating", "auto-restart")
	x.look(201, "200.5 failed exited with status 3 — bye")
	x.running(205, 1)
	x.look(206, "205 started by systemd, after it failed")

	// The same between two looks.
	x.crash(205, 500.2, "", "")
	x.running(500, 2)
	x.look(503, "500.2 failed exited with status 3 — bye", "500 started by systemd, after it failed")

	// Restarted on request, also when a look catches it stopping.
	x.st.ActiveState = "deactivating"
	x.look(600)
	x.ended("", "", systemd.Stop{Started: x.at(500), At: x.at(603.4), Asked: true, Restart: true})
	x.running(603, 0)
	x.look(605, "603 restarted")

	// Stopped, and started later.
	x.ended("inactive", "dead", systemd.Stop{Started: x.at(603), At: x.at(700.1), Asked: true})
	x.look(701, "700.1 stopped on request")
	x.look(706)
	x.st.ActiveState, x.st.SubState = "activating", "start-pre"
	x.look(710)
	x.running(712, 0)
	x.look(715, "712 started")

	// It ends by itself, and is given up on.
	x.crash(712, 713.1, "failed", "failed")
	x.stop.GaveUp = true
	x.look(720, "713.1 failed exited with status 3 — bye (systemd gave up restarting it)")
}

// A service that keeps failing doesn't fill the history.
func TestRecordCrashLoop(t *testing.T) {
	x := newRecTest(t)
	x.running(0, 0)
	x.look(1, "0 started")
	loop := func(from, n int) (events []history.Event) {
		for i := from; i < from+n; i++ {
			at := float64(100 + 10*i)
			x.crash(at-8, at, "activating", "auto-restart")
			events = append(events, x.r.observe(recSvc, x.st, x.at(at+1))...)
			x.running(at+2, i+1)
			events = append(events, x.r.observe(recSvc, x.st, x.at(at+3))...)
		}
		return events
	}
	const why = "exited with status 3 — bye"
	x.expect(loop(0, 200), "100 failed "+why, "102 started by systemd, after it failed", "110 failed "+why, "112 started by systemd, after it failed",
		"120 failed keeps failing: "+why)
	x.look(2100 + 50)
	x.r.save([]config.Service{recSvc})
	x.look(2100+70, "2092 started and it stays up, after it failed 200 times")

	// The next loop ends with systemd giving up.
	x.expect(loop(300, 5), "3100 failed "+why, "3102 started by systemd, after it failed", "3110 failed "+why, "3112 started by systemd, after it failed",
		"3120 failed keeps failing: "+why)
	x.crash(3142, 3143, "failed", "failed")
	x.stop.GaveUp = true
	x.look(3145, "3143 failed "+why+" (systemd gave up restarting it)")

	// Another one is stopped by hand while systemd waits to start it again.
	x.running(3200, 0)
	x.look(3201, "3200 started")
	loop(320, 4)
	x.crash(3338, 3340, "activating", "auto-restart")
	x.look(3341)
	x.st.ActiveState, x.st.SubState, x.st.Changed = "inactive", "dead", x.at(3342)
	x.look(3345, "3342 stopped on request, before systemd started it again")
	x.look(3350)
	x.running(3400, 0)
	x.look(3401, "3400 started")
}

// Of what a timer starts, only failures are news, and the first run after them.
func TestRecordTimed(t *testing.T) {
	x := newRecTest(t)
	x.st = systemd.Status{ActiveState: "inactive", SubState: "dead", Type: "oneshot"}
	x.look(0)
	run := func(sec float64, result string) {
		x.st.ActiveState, x.st.SubState, x.st.RunStarted, x.st.MainPID = "activating", "start", x.at(sec), 5
		x.look(sec + 1)
		x.ended("inactive", "dead", systemd.Stop{Started: x.at(sec), At: x.at(sec + 9), Result: result, Code: 1, Status: 2})
		if result != "" {
			x.st.ActiveState = "failed"
		}
	}
	run(100, "")
	x.look(110)
	run(200, "exit-code")
	x.look(210, "209 failed exited with status 2")
	run(300, "exit-code")
	x.look(310, "309 failed exited with status 2")
	run(400, "")
	x.look(410, "409 recovered ran without an error")
	run(500, "")
	x.look(510)
}

func TestRecordDeploy(t *testing.T) {
	x := newRecTest(t)
	x.running(0, 0)
	x.look(1, "0 started")
	result := "ok"
	restart := x.r.recordDeploys(func(watcher.Target, time.Time) (string, string) {
		x.ended("", "", systemd.Stop{At: time.Now(), Asked: true, Restart: true})
		x.st = systemd.Status{ActiveState: "active", RunStarted: time.Now(), Changed: time.Now()}
		if ev := x.r.observe(recSvc, x.st, time.Now()); len(ev) != 0 { // while the restart is being checked
			t.Errorf("the deploy's restart is recorded too: %+v", ev)
		}
		return result, ""
	})
	target := watcher.Target{Key: recSvc.Key(), Scope: recSvc.Scope, Unit: recSvc.Unit}
	restart(target, time.Now().Add(-2*time.Second))
	result = "failed"
	restart(target, time.Now().Add(-2*time.Second))
	restart(watcher.Target{Key: "self", Self: true}, time.Now())
	ev, _ := history.Load(x.r.path)
	if len(ev) != 2 || ev[0].Kind != history.Deployed || ev[0].Detail != "restarted with the new binary" || ev[1].Kind != history.DeployFailed || ev[0].Key() != recSvc.Key() {
		t.Errorf("%+v", ev)
	}
}

// What happens while the daemon is off is recorded once it's on again, and
// nothing is recorded twice.
func TestRecordAfterBreak(t *testing.T) {
	x := newRecTest(t)
	x.running(0, 0)
	x.look(1, "0 started")
	x.r.save([]config.Service{recSvc})
	again := func() {
		r := newRecorder(x.r.path, x.r.statePath)
		r.boot, r.lastStop = x.r.boot, x.r.lastStop
		x.r = r
	}
	again()
	x.look(50)

	again()
	x.crash(0, 100, "", "")
	x.running(105, 1)
	x.look(200, "100 failed exited with status 3 — bye", "105 started by systemd, after it failed")
	x.r.save([]config.Service{recSvc})

	// The computer restarts: that stopped it.
	again()
	x.ended("", "", systemd.Stop{Started: x.at(105), At: x.at(300), Asked: true})
	x.r.boot = x.at(400)
	x.running(420, 0)
	x.look(430, "420 started after the computer restarted")

	// A service that isn't tracked any more is forgotten.
	x.r.save(nil)
	again()
	if len(x.r.seen) != 0 {
		t.Errorf("still known: %+v", x.r.seen)
	}
}

// Without the journal, a system service's restarts and stops are still seen.
func TestRecordWithoutJournal(t *testing.T) {
	x := newRecTest(t)
	x.running(0, 0)
	x.look(1, "0 started")
	x.running(100, 0)
	x.look(101, "100 restarted")
	x.running(200, 1)
	x.look(201, "200 restarted by systemd, after it ended")
	x.st.ActiveState, x.st.SubState, x.st.Changed = "inactive", "dead", x.at(300)
	x.look(301, "300 stopped")
}

func TestRecordHealth(t *testing.T) {
	x := newRecTest(t)
	refused, fine := health.Result{Err: fmt.Errorf("dial: %w", syscall.ECONNREFUSED)}, health.Result{Code: 200}
	check := func(sec float64, a health.Result, due bool, want ...string) {
		t.Helper()
		if got := x.r.healthDue(recSvc, x.st, x.at(sec)); got != due {
			t.Errorf("at %v: due is %v", sec, got)
		} else if due {
			x.expect(x.r.answered(recSvc, a, x.at(sec)), want...)
		}
	}
	x.running(0, 0)
	x.look(1, "0 started")
	check(5, refused, false) // it's still starting
	check(35, fine, true)
	check(40, fine, false)
	check(95, refused, true) // once can be bad luck
	check(100, fine, true)
	check(160, refused, true)
	check(165, refused, true, "160 down connection refused")
	check(170, health.Result{Err: errors.New("x")}, true)
	x.running(180, 0)
	check(181, fine, true, "181 up after 21s")
	check(186, fine, false)
	x.st.ActiveState = "inactive"
	check(300, refused, false)
	x.running(400, 0)
	if x.r.healthDue(config.Service{Unit: recSvc.Unit, Scope: recSvc.Scope}, x.st, x.at(500)) {
		t.Error("a service without a URL is checked")
	}
}

func TestBootTime(t *testing.T) {
	if b := bootTime(); b.IsZero() || b.After(time.Now()) {
		t.Errorf("boot time %v", b)
	}
}
