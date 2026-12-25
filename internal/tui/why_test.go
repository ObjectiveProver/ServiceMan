package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"serviceman/internal/config"
	"serviceman/internal/systemd"
)

// fakeBins puts shell scripts, by name, first on the PATH, so tests never
// reach the real systemd or journal.
func fakeBins(t *testing.T, scripts map[string]string) {
	t.Helper()
	dir := t.TempDir()
	for name, s := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

func TestExplainStop(t *testing.T) {
	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.Local)
	at := now.Add(-3*time.Hour - 20*time.Minute)
	failed := systemd.Status{ActiveState: "failed", SubState: "failed"}
	for name, c := range map[string]struct {
		s    systemd.Stop
		st   systemd.Status
		want string
	}{
		"crash": {systemd.Stop{Started: at.Add(-200 * time.Millisecond), At: at, Result: "exit-code", Code: 1, Status: 1, LastLine: "cannot open config", GaveUp: true, Restarts: 3}, failed,
			"web.service stopped 3h 20m ago (14:40), 0.2s after starting: exited with status 1.\nIts last line: cannot open config\nsystemd restarted it 3 times, then gave up."},
		"running again": {systemd.Stop{Started: at.Add(-48 * time.Hour), At: at.Add(-24 * time.Hour), Asked: true, Restart: true},
			systemd.Status{ActiveState: "active", SubState: "running", Since: at.Add(-24 * time.Hour)},
			"web.service stopped 1d 3h ago (Dec 24 14:40), 1d after starting: was restarted on request.\nIt's running again, for 1d 3h."},
		"restarting": {systemd.Stop{At: at, Started: at.Add(-time.Second), Result: "signal", Code: 2, Status: 9},
			systemd.Status{ActiveState: "activating", SubState: "auto-restart", NRestarts: 1},
			"web.service stopped 3h 20m ago (14:40), 1.0s after starting: was killed by signal 9 (killed).\nsystemd keeps restarting it (once so far)."},
		"missing file": {systemd.Stop{At: at, Result: "resources", Detail: "Failed to load environment files: No such file or directory"}, failed,
			"web.service failed to start 3h 20m ago (14:40): Failed to load environment files: No such file or directory."},
		"ExecStartPre=": {systemd.Stop{Started: at.Add(-time.Second), At: at, NeverUp: true, Result: "exit-code", Code: 1, Status: 1, Command: "ExecStartPre"}, failed,
			"web.service failed to start 3h 20m ago (14:40): its ExecStartPre= command exited with status 1."},
		"condition": {systemd.Stop{At: at, Skipped: true, Detail: "ConditionPathExists=/x"}, systemd.Status{ActiveState: "inactive"},
			"web.service wasn't started 3h 20m ago (14:40): ConditionPathExists=/x isn't met."},
		"oneshot": {systemd.Stop{Started: at.Add(-12 * time.Second), At: at, LastLine: "backed up"}, systemd.Status{Type: "oneshot", ActiveState: "inactive"},
			"web.service finished 3h 20m ago (14:40), 12s after starting, without an error.\nIts last line: backed up"},
		"failed oneshot": {systemd.Stop{Started: at.Add(-40 * time.Minute), At: at, NeverUp: true, Result: "exit-code", Code: 1, Status: 2}, systemd.Status{Type: "oneshot", ActiveState: "failed"},
			"web.service failed 3h 20m ago (14:40), 40m after starting: exited with status 2."},
		"by itself, time unknown": {systemd.Stop{Started: at}, systemd.Status{ActiveState: "inactive"},
			"web.service stopped: ended on its own, without an error."},
	} {
		if got := strings.Join(explainStop("web.service", c.s, c.st, now), "\n"); got != c.want {
			t.Errorf("%s:\n%s\nwant\n%s", name, got, c.want)
		}
	}
}

// What is said when nothing is known about the last run.
func TestWhyLinesUnknown(t *testing.T) {
	user, sys := config.Service{Unit: "a.service", Scope: config.User}, config.Service{Unit: "b.service", Scope: config.System}
	for _, c := range []struct {
		svc    config.Service
		st     systemd.Status
		want   string
		hidden bool
	}{
		{user, systemd.Status{LoadState: "not-found", ActiveState: "inactive"}, "systemd has no unit called a.service.", false},
		{user, systemd.Status{LoadState: "bad-setting", ActiveState: "inactive"}, "systemd can't use a.service's unit file (M-x \"Check unit file\" says why).", false},
		{user, systemd.Status{LoadState: "loaded", ActiveState: "inactive"}, "a.service isn't running, and the journal doesn't show that it ever was.", false},
		{sys, systemd.Status{LoadState: "loaded", ActiveState: "active"}, "b.service is running, and the journal doesn't show it stopping before.", true},
	} {
		lines, _ := whyLines(c.svc, c.st, foundStop{hidden: c.hidden}, time.Now())
		if lines[0] != c.want || (lines[len(lines)-1] == journalHidden) != c.hidden {
			t.Errorf("%s %s: %q", c.svc.Unit, c.st.LoadState, lines)
		}
	}
}

// An answer takes the lines it needs, up to a limit, and stays until the
// next key.
func TestAnswer(t *testing.T) {
	m := screensModel(t)
	m.Update(answerMsg{lines: []string{"first " + strings.Repeat("word ", 40), "second"}, bad: true})
	m.Update(clearMsgMsg{m.msgSeq})
	view := strings.Split(ansi.Strip(m.View()), "\n")
	if len(view) != m.h {
		t.Fatalf("%d lines, want %d", len(view), m.h)
	}
	if end := view[len(view)-4:]; !strings.HasPrefix(end[1], "  first word") || !strings.HasPrefix(end[2], "  word") || end[3] != "  second" {
		t.Errorf("the answer isn't at the bottom, wrapped:\n%s", strings.Join(end, "\n"))
	}
	m.handleKey(keyCG)
	if m.msg != "Quit" || m.msgKeep {
		t.Errorf("after a key: %q, kept %v", m.msg, m.msgKeep)
	}

	m.Update(answerMsg{lines: strings.Split(strings.Repeat("x\n", 20)+"x", "\n")})
	view = strings.Split(ansi.Strip(m.View()), "\n")
	if view[len(view)-1] != "  … and 14 more lines" || view[len(view)-maxAnswerLines] != "  x" {
		t.Errorf("a long answer:\n%s", strings.Join(view[len(view)-10:], "\n"))
	}
}

func TestCheckUnit(t *testing.T) {
	fakeBins(t, map[string]string{"systemd-analyze": `case "$*" in *good*) exit 0;; esac
echo "/home/u/.config/systemd/user/web.service:5: Unknown key 'ExecStrat' in section [Service], ignoring."
echo "web.service: Command /x is not executable: No such file or directory"
exit 1`})
	m := screensModel(t)
	got := m.checkUnit(config.Service{Unit: "web.service", Scope: config.User})().(answerMsg)
	want := []string{"web.service has 2 problems:", "web.service line 5: Unknown key 'ExecStrat' in section [Service], ignoring.", "Command /x is not executable: No such file or directory"}
	if !got.bad || strings.Join(got.lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("%+v", got)
	}
	if got := m.checkUnit(config.Service{Unit: "good.service", Scope: config.User})().(answerMsg); got.bad || len(got.lines) != 1 {
		t.Errorf("a good unit: %+v", got)
	}
}

func TestResetFailedOnlyWhenFailed(t *testing.T) {
	m := screensModel(t)
	svc := m.cfg.Services[0]
	run := commandNamed("Reset failed").run
	m.status[svc.Key()] = systemd.Status{ActiveState: "active"}
	if cmd := run(m, &svc); cmd != nil || m.msg != "web.service isn't in a failed state" {
		t.Errorf("an active service: %q", m.msg)
	}
	m.status[svc.Key()] = systemd.Status{ActiveState: "failed"}
	if cmd := run(m, &svc); cmd == nil || m.msg != "reset-failed web.service…" {
		t.Errorf("a failed service: %q", m.msg)
	}
}
