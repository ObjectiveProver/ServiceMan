package systemd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"serviceman/internal/config"
)

// journalSample is what systemd 259 logged about a unit that ended in a
// known way (testdata/journal).
func journalSample(t *testing.T, name string) []LogLine {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "journal", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	log := parseLog(b)
	if len(log) == 0 || log[0].Time.Year() != 2026 || !log[0].Systemd {
		t.Fatalf("%s: read %+v", name, log)
	}
	return log
}

func TestParseStops(t *testing.T) {
	for name, want := range map[string]struct {
		runs   int
		cause  string
		detail string
		check  func(s Stop) bool
	}{
		"cond":     {1, "ConditionPathExists=/nonexistent isn't met", "ConditionPathExists=/nonexistent", func(s Stop) bool { return s.Skipped }},
		"limit":    {3, "exited with status 4", "", func(s Stop) bool { return s.GaveUp && s.Restarts == 3 && s.RanFor() > 0 }},
		"pre":      {1, "its ExecStartPre= command exited with status 1", "", func(s Stop) bool { return s.NeverUp && !s.FailedToRun() }},
		"stubborn": {1, "was asked to stop, took too long (TimeoutStopSec=) and was killed", "State 'stop-sigterm' timed out. Killing.", func(s Stop) bool { return s.Asked }},
		"seg":      {1, "crashed with signal 11 (segmentation fault)", "", func(s Stop) bool { return s.Code == 3 && !s.NeverUp }},
		"hand":     {3, "was stopped on request (ServiceMan, systemctl, another unit or a shutdown)", "", func(s Stop) bool { return s.Asked && !s.Restart }},
		"exec":     {1, "systemd couldn't run its program (status 203)", "Unable to locate executable '/nonexistent/program': No such file or directory", Stop.FailedToRun},
		"env":      {1, "systemd couldn't start it", "Failed to load environment files: No such file or directory", Stop.FailedToRun},
	} {
		stops, open := parseStops(journalSample(t, name))
		if len(stops) != want.runs || open != nil {
			t.Errorf("%s: %d runs ended and %v is open, want %d and none", name, len(stops), open, want.runs)
			continue
		}
		s := stops[len(stops)-1]
		if s.Cause() != want.cause || s.Detail != want.detail || s.At.IsZero() || !want.check(s) {
			t.Errorf("%s: %q, detail %q\n%+v", name, s.Cause(), s.Detail, s)
		}
	}

	// The second of the runs stopped by hand ended in a restart.
	if stops, _ := parseStops(journalSample(t, "hand")); !stops[1].Restart || stops[1].Cause() != "was restarted on request" {
		t.Errorf("restarted by hand: %+v", stops[1])
	}
	// A program that ends without an error leaves only its start.
	stops, open := parseStops(journalSample(t, "clean"))
	if len(stops) != 0 || open == nil || open.Started.IsZero() || open.Cause() != "ended on its own, without an error" {
		t.Errorf("clean: %+v, open %+v", stops, open)
	}
}

// Runs that systemd didn't see the end of: followed by another start, in the
// same boot or in a later one.
func TestParseStopsWithoutEnd(t *testing.T) {
	start := journalSample(t, "clean")[0]
	again, later := start, start
	again.Time = start.Time.Add(time.Hour)
	later.Time, later.boot = start.Time.Add(2*time.Hour), "b2"
	stops, open := parseStops([]LogLine{start, again, later})
	if len(stops) != 2 || open == nil || open.boot != "b2" {
		t.Fatalf("%+v, open %+v", stops, open)
	}
	if stops[0].Lost || !stops[0].next.Equal(again.Time) {
		t.Errorf("ended by itself: %+v", stops[0])
	}
	if !stops[1].Lost {
		t.Errorf("cut off by a restart of the computer: %+v", stops[1])
	}
}

// Oneshot units are over when they finish, warnings about the unit file
// aren't a reason to stop, and older systemd versions word a skipped start
// differently.
func TestParseStopsWording(t *testing.T) {
	at := time.Unix(1798229091, 0)
	line := func(id, text string, prio int) LogLine {
		at = at.Add(time.Second)
		return LogLine{Time: at, Text: text, id: id, priority: prio, boot: "b1", fields: map[string]string{"UNIT_RESULT": "exit-code"}}
	}
	_, open := parseStops([]LogLine{line(msgStarting, "Starting app.service...", 6), line(msgStarted, "Finished app.service.", 6)})
	if open == nil || open.RanFor() != time.Second {
		t.Errorf("oneshot: %+v", open)
	}
	stops, _ := parseStops([]LogLine{
		line("", "/etc/app.service:5: Unknown key 'X' in section [Service], ignoring.", 4),
		line(msgStarted, "Started app.service.", 6),
		line(msgFailure, "app.service: Failed with result 'exit-code'.", 4),
	})
	if len(stops) != 1 || stops[0].Detail != "" {
		t.Errorf("a warning about the unit file: %+v", stops)
	}
	stops, _ = parseStops([]LogLine{line(msgStarted, "app was skipped because of an unmet condition check (ConditionPathExists=/x).", 6)})
	if len(stops) != 1 || stops[0].Cause() != "ConditionPathExists=/x isn't met" {
		t.Errorf("skipped: %+v", stops)
	}
}

// What systemctl show remembers, for when the journal can't be read.
func TestStatusStop(t *testing.T) {
	at := time.Unix(1798229091, 0)
	for want, st := range map[string]Status{
		"exited with status 3":               {ActiveState: "failed", Result: "exit-code", ExitCode: 1, ExitStatus: 3, RunStarted: at.Add(-time.Second), Changed: at.Add(time.Hour), RunTime: time.Second},
		"was killed by signal 9 (killed)":    {ActiveState: "failed", Result: "signal", ExitCode: 2, ExitStatus: 9, RunStarted: at.Add(-time.Second), Changed: at.Add(time.Hour), RunTime: time.Second},
		"ended on its own, without an error": {ActiveState: "inactive", Result: "success", ExitCode: 1, SelfExit: true, RunStarted: at.Add(-time.Second), Changed: at.Add(time.Hour), RunTime: time.Second},
		"was stopped on request (ServiceMan, systemctl, another unit or a shutdown)": {ActiveState: "inactive", Result: "success", RunStarted: at.Add(-time.Second), Changed: at.Add(time.Hour), RunTime: time.Second},
	} {
		if s := st.Stop(); s.Cause() != want || !s.At.Equal(at) || s.RanFor() != time.Second {
			t.Errorf("%q, want %q: %+v", s.Cause(), want, s)
		}
	}
	if s := (Status{Type: "oneshot", ActiveState: "inactive", Result: "success", ExitCode: 1, RunStarted: at, RunTime: time.Second}).Stop(); s.Asked {
		t.Errorf("a oneshot that ended passes for a stopped one: %+v", s)
	}
	mount := Status{ActiveState: "failed", Result: "exit-code", Changed: at}
	if c := mount.Stop().Cause(); c != "its command failed (exit-code)" {
		t.Errorf("a mount: %q", c)
	}
}

// fakeBin puts a shell script called name first on the PATH; it logs its
// arguments to the returned file.
func fakeBin(t *testing.T, name, script string) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n"+script), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return log
}

// hideJournal makes the system journal one that this user can't read.
func hideJournal(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "machine"), 0o755)
	os.Symlink(filepath.Join(dir, "none"), filepath.Join(dir, "machine", "system.journal")) // can't be opened, root or not
	old := journalDirs
	journalDirs = []string{dir}
	t.Cleanup(func() { journalDirs = old })
}

func TestJournalHidden(t *testing.T) {
	hideJournal(t)
	if !JournalHidden(config.System) || JournalHidden(config.User) {
		t.Error("a system journal that can't be opened is hidden, and a user's own isn't")
	}
	p := filepath.Join(journalDirs[0], "machine", "system.journal")
	os.Remove(p)
	if JournalHidden(config.System) {
		t.Error("hidden without a journal")
	}
	os.WriteFile(p, nil, 0o644)
	if JournalHidden(config.System) {
		t.Error("hidden though it can be read")
	}
}

// LastStop asks for the program's last line within the run that ended, and
// falls back to the status when the journal can't be read.
func TestLastStop(t *testing.T) {
	limit, _ := filepath.Abs("testdata/journal/limit.json")
	log := fakeBin(t, "journalctl", `case "$*" in
*_SYSTEMD_USER_UNIT=app.service*) echo '{"MESSAGE":"cannot open config","__REALTIME_TIMESTAMP":"1798229141000000"}'; echo '{"MESSAGE":" ","__REALTIME_TIMESTAMP":"1798229141000001"}' ;;
*USER_UNIT=app.service*) cat `+limit+` ;;
esac
`)
	hideJournal(t)
	failed := Status{ActiveState: "failed", Result: "exit-code", ExitCode: 1, ExitStatus: 7}
	s, ok, hidden, err := LastStop(config.User, "app.service", failed)
	if err != nil || !ok || hidden || s.Status != 4 || s.LastLine != "cannot open config" {
		t.Errorf("user service: %+v, ok %v, hidden %v, %v", s, ok, hidden, err)
	}
	args, _ := os.ReadFile(log)
	if !strings.Contains(string(args), "--since="+journalTime(s.Started)) || !strings.Contains(string(args), "--until=") {
		t.Errorf("the last line isn't looked for in the last run:\n%s", args)
	}

	s, ok, hidden, err = LastStop(config.System, "app.service", failed)
	if err != nil || !ok || !hidden || s.Status != 7 {
		t.Errorf("system service: %+v, ok %v, hidden %v, %v", s, ok, hidden, err)
	}
	if _, ok, _, _ := LastStop(config.System, "app.service", Status{ActiveState: "inactive"}); ok {
		t.Error("knows how a unit that never ran stopped")
	}
}

func TestVerify(t *testing.T) {
	log := fakeBin(t, "systemd-analyze", `case "$*" in *good*) exit 0;; esac
echo "/u/bad.service:5: Unknown key 'X' in section [Service], ignoring." >&2
exit 1
`)
	if p, err := Verify(config.User, "good.service"); p != nil || err != nil {
		t.Errorf("good: %q, %v", p, err)
	}
	if p, err := Verify(config.System, "bad.service"); len(p) != 1 || !strings.HasPrefix(p[0], "/u/bad.service:5: ") || err != nil {
		t.Errorf("bad: %q, %v", p, err)
	}
	args, _ := os.ReadFile(log)
	if want := "--user verify --man=no --recursive-errors=no -- good.service\nverify --man=no --recursive-errors=no -- bad.service\n"; string(args) != want {
		t.Errorf("ran %q", args)
	}
}

func TestListFailed(t *testing.T) {
	fakeBin(t, "systemctl", `case "$*" in
"--user list-units"*) echo "old.service loaded failed failed Old"; echo "gone.service loaded failed failed Gone" ;;
"list-units"*) echo "disk.mount loaded failed failed Disk" ;;
"--user show"*) printf 'ActiveState=failed\nResult=exit-code\nStateChangeTimestamp=@100\n\nActiveState=inactive\n' ;;
"show"*) printf 'ActiveState=failed\nResult=exit-code\nStateChangeTimestamp=@200\n' ;;
esac
`)
	got, err := ListFailed()
	if err != nil || len(got) != 2 || got[0].Unit != "disk.mount" || got[0].Scope != config.System || got[1].Unit != "old.service" || got[1].Scope != config.User {
		t.Errorf("%+v, %v", got, err)
	}
}

// While systemd waits to start a unit again, its status still says how the
// last run ended, for when the journal can't be read.
func TestLastStopWaiting(t *testing.T) {
	fakeBin(t, "journalctl", "")
	hideJournal(t)
	at := time.Unix(1798229141, 0)
	st := Status{ActiveState: "activating", SubState: "auto-restart", Result: "exit-code", ExitCode: 1, ExitStatus: 4, RunStarted: at, RunTime: time.Second}
	s, ok, hidden, err := LastStop(config.System, "app.service", st)
	if err != nil || !ok || !hidden || s.Status != 4 || !s.At.Equal(at.Add(time.Second)) {
		t.Errorf("%+v, ok %v, hidden %v, %v", s, ok, hidden, err)
	}
	st.SubState = "start"
	if s, ok, _, _ := LastStop(config.System, "app.service", st); ok {
		t.Errorf("a unit that's starting: %+v", s)
	}
}
