package systemd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"serviceman/internal/config"
)

// Stop is how a unit's last run ended.
type Stop struct {
	Started, At time.Time // zero when unknown
	Asked       bool      // by systemctl, another unit or a shutdown
	Restart     bool      // as part of a restart that was asked for
	Skipped     bool      // systemd didn't start it: a Condition…= isn't met (Detail)
	NeverUp     bool      // it failed while it was still starting
	Lost        bool      // the computer restarted before systemd logged the end
	Result      string    // systemd's name for the failure, e.g. "exit-code"; "" when it ended cleanly
	Command     string    // the command that failed when it isn't ExecStart=, e.g. "ExecStartPre"
	Code        int       // of the process: 1 exited, 2 killed, 3 dumped core; 0 unknown
	Status      int       // its exit status, or the signal's number
	Detail      string    // systemd's own words on what went wrong, if it said more than the result
	Restarts    int       // how many times in a row systemd had restarted it by then
	GaveUp      bool      // systemd didn't restart it again: too many starts in a short time
	LastLine    string    // the last thing the program wrote in this run

	boot string
	next time.Time // when the next run started, if it's known
}

// Cause says why, as the end of a sentence about the unit: "exited with
// status 1".
func (s Stop) Cause() string {
	switch {
	case s.Skipped:
		if s.Detail == "" {
			return "a condition in its unit file isn't met"
		}
		return s.Detail + " isn't met"
	case s.Lost:
		return "unknown, the computer went off or restarted before systemd logged why"
	case s.Asked && s.Result == "timeout":
		return "was asked to stop, took too long (TimeoutStopSec=) and was killed"
	case s.Asked && s.Result == "exit-code":
		return fmt.Sprintf("was asked to stop, and exited with status %d", s.Status)
	case s.Asked && s.Restart:
		return "was restarted on request"
	case s.Asked:
		return "was stopped on request (ServiceMan, systemctl, another unit or a shutdown)"
	}
	who := ""
	if s.Command != "" {
		who = "its " + s.Command + "= command "
	}
	switch s.Result {
	case "exit-code", "signal", "core-dump":
		if s.Code == 0 { // a mount, for example, doesn't say more
			return "its command failed (" + s.Result + ")"
		}
	}
	switch s.Result {
	case "", "success":
		return "ended on its own, without an error"
	case "exit-code":
		// 200–245 are systemd's own: it failed before the program ran.
		if s.Status >= 200 && s.Status <= 245 {
			return fmt.Sprintf("systemd couldn't run its program (status %d)", s.Status)
		}
		return fmt.Sprintf("%sexited with status %d", who, s.Status)
	case "signal":
		return fmt.Sprintf("%swas killed by signal %d (%s)", who, s.Status, syscall.Signal(s.Status))
	case "core-dump":
		return fmt.Sprintf("%scrashed with signal %d (%s)", who, s.Status, syscall.Signal(s.Status))
	case "oom-kill":
		return "ran out of memory and was killed"
	case "timeout":
		return "took too long to start, or ran longer than allowed (TimeoutStartSec=, RuntimeMaxSec=)"
	case "watchdog":
		return "stopped responding to systemd (WatchdogSec=)"
	case "resources":
		return "systemd couldn't start it"
	case "protocol":
		return "didn't report that it was ready, as its Type= requires"
	case "start-limit-hit":
		return "was started too many times in a short time"
	}
	return "failed (" + s.Result + ")"
}

// RanFor is how long the run lasted (0 when unknown).
func (s Stop) RanFor() time.Duration {
	if s.Started.IsZero() || !s.At.After(s.Started) {
		return 0
	}
	return s.At.Sub(s.Started)
}

// FailedToRun reports whether systemd failed before the program ran, so the
// reason is in Detail and not in what the program wrote.
func (s Stop) FailedToRun() bool {
	return s.Result == "resources" || (s.Result == "exit-code" && s.Status >= 200 && s.Status <= 245)
}

// Stop is what systemd remembers about how the unit's last run ended, without
// the journal's details. It means something only while the unit isn't running.
func (st Status) Stop() Stop {
	s := Stop{At: st.Changed, Result: st.Result, Code: st.ExitCode, Status: st.ExitStatus, Restarts: st.NRestarts}
	if s.Result == "success" {
		// A oneshot doesn't get to the active state, so SelfExit can't tell.
		s.Result, s.Asked = "", !st.SelfExit && st.Type != "oneshot"
	}
	if st.RunTime > 0 && !st.RunStarted.IsZero() {
		s.Started, s.At = st.RunStarted, st.RunStarted.Add(st.RunTime)
	}
	return s
}

// ------------------------------------------------------------------ journal

// The journal's message IDs for what systemd does to a unit (see
// systemd's sd-messages.h).
const (
	msgStarting  = "7d4958e842da4a758f6c1cdc7b36dcc5"
	msgStarted   = "39f53479d3a045ac8e11786248231fbf"
	msgStopping  = "de5b426a63be47a7b6ac3eaac82e2f6f"
	msgStopped   = "9d1aaa27d60140bd96365438aad20286"
	msgSuccess   = "7ad2d189f7e94e70a38c781354912448"
	msgFailure   = "d9b373ed55a64feb8242e02dbe79a49c"
	msgExit      = "98e322203f7a4ed290d09fe03c09fe15"
	msgRestart   = "5eb03494b6584870a536b337290809b3"
	msgStartFail = "be02cf6855d2428ba40df7e9d022f03d"
	msgSpawnFail = "641257651c1b4ec9a8624d7a40a9e1e7"
)

// LogLine is one journal message.
type LogLine struct {
	Time     time.Time
	Text     string
	Systemd  bool // systemd's words about the unit, not the unit's own output
	priority int
	id, boot string
	fields   map[string]string
}

const journalFields = "MESSAGE,MESSAGE_ID,PRIORITY,UNIT,USER_UNIT,EXIT_CODE,EXIT_STATUS,COMMAND,UNIT_RESULT,JOB_TYPE,N_RESTARTS"

// parseLog reads the output of journalctl -o json.
func parseLog(out []byte) []LogLine {
	var lines []LogLine
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 64*1024), 16<<20)
	for sc.Scan() {
		if l, ok := parseLogLine(sc.Bytes()); ok {
			lines = append(lines, l)
		}
	}
	return lines
}

func parseLogLine(b []byte) (LogLine, bool) {
	var raw map[string]any
	if json.Unmarshal(b, &raw) != nil {
		return LogLine{}, false
	}
	f := map[string]string{}
	for k, v := range raw {
		switch v := v.(type) {
		case string:
			f[k] = v
		case []any: // bytes, when the text isn't plain UTF-8
			b := make([]byte, 0, len(v))
			for _, n := range v {
				if n, ok := n.(float64); ok {
					b = append(b, byte(n))
				}
			}
			f[k] = strings.ToValidUTF8(string(b), "�")
		}
	}
	us, _ := strconv.ParseInt(f["__REALTIME_TIMESTAMP"], 10, 64)
	prio, err := strconv.Atoi(f["PRIORITY"])
	if err != nil {
		prio = 6
	}
	return LogLine{Time: time.UnixMicro(us), Text: f["MESSAGE"], Systemd: f["UNIT"] != "" || f["USER_UNIT"] != "",
		priority: prio, id: f["MESSAGE_ID"], boot: f["_BOOT_ID"], fields: f}, true
}

// journal runs journalctl -o json with args.
func journal(args ...string) ([]LogLine, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ShowTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "journalctl", append([]string{"-q", "--no-pager", "-o", "json", "--output-fields=" + journalFields}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(errb.String()); msg != "" {
			err = errors.New(msg)
		}
		return nil, err
	}
	return parseLog(out.Bytes()), nil
}

// journalDirs are where journald keeps its files, in a directory per machine.
var journalDirs = []string{"/var/log/journal", "/run/log/journal"}

// JournalHidden reports whether this user can't read what a unit of the scope
// logged. journalctl doesn't say so: it just finds nothing.
func JournalHidden(scope config.Scope) bool {
	if scope == config.User {
		return false
	}
	found := false
	for _, d := range journalDirs {
		files, _ := filepath.Glob(filepath.Join(d, "*", "system.journal"))
		for _, p := range files {
			f, err := os.Open(p)
			if err == nil {
				f.Close()
				return false
			}
			found = true
		}
	}
	return found
}

// managerMatch selects what systemd says about a unit, and unitMatch what
// the unit's own processes write.
func managerMatch(scope config.Scope, unit string) []string {
	if scope == config.User {
		return []string{"USER_UNIT=" + unit, "_UID=" + strconv.Itoa(os.Getuid())}
	}
	return []string{"UNIT=" + unit, "_PID=1"}
}

func unitMatch(scope config.Scope, unit string) []string {
	if scope == config.User {
		return []string{"_SYSTEMD_USER_UNIT=" + unit, "_UID=" + strconv.Itoa(os.Getuid())}
	}
	return []string{"_SYSTEMD_UNIT=" + unit}
}

// Tail is the unit's last n journal lines, its own and systemd's.
func Tail(scope config.Scope, unit string, n int) ([]LogLine, error) {
	flag := "--unit=" + unit
	if scope == config.User {
		flag = "--user-unit=" + unit
	}
	return journal("-n", strconv.Itoa(n), flag)
}

// journalTime is t as journalctl's --since and --until take it.
func journalTime(t time.Time) string {
	return fmt.Sprintf("@%d.%06d", t.Unix(), t.Nanosecond()/1000)
}

// LastStop finds how the unit's last run ended; st is its current status.
// systemd forgets most of it once a stopped unit isn't needed by another, so
// it comes from the journal first. ok is false when neither knows. hidden is
// true when the journal may know, but this user can't read it.
func LastStop(scope config.Scope, unit string, st Status) (s Stop, ok, hidden bool, err error) {
	hidden = JournalHidden(scope)
	log, err := journal(append([]string{"-n", "200"}, managerMatch(scope, unit)...)...)
	stops, open := parseStops(log)
	if open != nil && !IsRunning(st.ActiveState) && st.ActiveState != "deactivating" {
		// It isn't running any more and nothing went wrong: systemd doesn't
		// always log that a program ended by itself.
		if open.At.IsZero() {
			open.Lost = open.boot != bootID()
			if !open.Lost && st.SelfExit && !open.Started.IsZero() {
				open.At = open.Started.Add(st.RunTime)
			}
		}
		stops = append(stops, *open)
	}
	if len(stops) == 0 {
		if st.ActiveState == "failed" || (st.RunTime > 0 && (st.ActiveState == "inactive" || strings.HasPrefix(st.SubState, "auto-restart"))) {
			return st.Stop(), true, hidden, nil
		}
		return Stop{}, false, hidden, err
	}
	s = stops[len(stops)-1]
	if s.Result != "" || (!s.Asked && !s.Skipped && !s.Lost) {
		s.LastLine = lastLine(scope, unit, s)
	}
	return s, true, hidden, nil
}

// lastLine is the last thing the unit's processes wrote during a run ("" for
// nothing, or when they never ran).
func lastLine(scope config.Scope, unit string, s Stop) string {
	if s.Started.IsZero() || s.FailedToRun() {
		return ""
	}
	args := []string{"-n", "10", "--since=" + journalTime(s.Started)}
	// Until a moment after the end: the journal may get the last output after
	// systemd's own message.
	until := s.next
	if t := s.At.Add(50 * time.Millisecond); !s.At.IsZero() && (until.IsZero() || t.Before(until)) {
		until = t
	}
	if !until.IsZero() {
		args = append(args, "--until="+journalTime(until))
	}
	log, _ := journal(append(args, unitMatch(scope, unit)...)...)
	for i := len(log) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(log[i].Text); t != "" {
			return t
		}
	}
	return ""
}

// parseStops finds the runs in what systemd logged about a unit: the ones
// that ended, oldest first, and the one that hasn't (nil for none).
func parseStops(log []LogLine) (stops []Stop, open *Stop) {
	var (
		starting bool   // open is between "Starting" and "Started"
		restarts int    // for the next run
		detail   string // said before any run began, e.g. a missing .env file
		gaveUp   bool   // the next failure repeats the last one
	)
	last := func() *Stop {
		if len(stops) == 0 {
			return &Stop{}
		}
		return &stops[len(stops)-1]
	}
	begin := func(l LogLine) {
		if open != nil { // it ended without a word
			open.Lost = open.At.IsZero() && open.boot != l.boot
			stops = append(stops, *open)
		}
		last().next = l.Time
		open = &Stop{Started: l.Time, Restarts: restarts, boot: l.boot}
		restarts, detail, gaveUp, starting = 0, "", false, false
	}
	end := func(l LogLine) {
		open.At = l.Time
		stops, open = append(stops, *open), nil
	}
	for _, l := range log {
		switch l.id {
		case msgStarting:
			begin(l)
			starting = true
		case msgStarted:
			switch {
			case strings.HasPrefix(l.Text, "Started "):
				if open == nil || !starting {
					begin(l)
				}
				starting = false
			case strings.HasPrefix(l.Text, "Finished "):
				if open != nil { // a oneshot: it's over, unless it has RemainAfterExit=
					open.At = l.Time
				}
			case strings.Contains(l.Text, "skipped"):
				stops = append(stops, Stop{At: l.Time, Skipped: true, Detail: unmetCondition(l.Text), boot: l.boot})
			}
		case msgStopping:
			if open == nil {
				open = &Stop{boot: l.boot}
			}
			open.Asked = true
		case msgStopped:
			if open != nil {
				open.Restart = l.fields["JOB_TYPE"] == "restart"
				end(l)
			} else if s := last(); s.Asked {
				s.Restart = l.fields["JOB_TYPE"] == "restart"
			}
		case msgSuccess:
			if open != nil {
				end(l)
			}
		case msgExit:
			if open == nil {
				open = &Stop{boot: l.boot}
			}
			if open.Code == 0 { // the first to fail, not what ExecStopPost= did later
				open.Code = map[string]int{"exited": 1, "killed": 2, "dumped": 3}[l.fields["EXIT_CODE"]]
				open.Status, _ = strconv.Atoi(l.fields["EXIT_STATUS"])
				if c := l.fields["COMMAND"]; c != "ExecStart" {
					open.Command = c
				}
			}
		case msgFailure:
			if gaveUp {
				gaveUp = false
				continue
			}
			if open == nil {
				open = &Stop{Detail: detail, NeverUp: detail != "", Restarts: restarts, boot: l.boot}
				restarts, detail = 0, ""
			}
			open.Result = l.fields["UNIT_RESULT"]
			open.NeverUp = (open.NeverUp || starting) && !open.Asked
			end(l)
		case msgRestart:
			restarts, _ = strconv.Atoi(l.fields["N_RESTARTS"])
		case msgStartFail:
		default:
			// "<unit>: <problem>". Complaints about the unit file name the
			// file instead, and don't stop a unit.
			_, what, ok := strings.Cut(l.Text, ": ")
			switch {
			case !ok || strings.HasPrefix(l.Text, "/") || (l.priority > 4 && l.id != msgSpawnFail):
			case strings.HasPrefix(what, "Start request repeated too quickly"):
				gaveUp = len(stops) > 0
				last().GaveUp, last().Restarts = true, max(last().Restarts, restarts)
				restarts = 0
			case open != nil && open.Detail == "":
				open.Detail = what
			case open == nil && detail == "":
				detail = what
			}
		}
	}
	return stops, open
}

// unmetCondition is the condition in "x.service was skipped because of an
// unmet condition check (ConditionPathExists=/x)." or the like.
func unmetCondition(msg string) string {
	i := strings.Index(msg, "Condition")
	if i < 0 {
		return ""
	}
	return strings.TrimRight(msg[i:], ").")
}

// bootID is the running system's, as the journal writes it.
func bootID() string {
	b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.ReplaceAll(strings.TrimSpace(string(b)), "-", "")
}
