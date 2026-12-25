package systemd

import (
	"cmp"
	"context"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"serviceman/internal/config"
)

type Status struct {
	Unit          string
	Description   string
	LoadState     string
	ActiveState   string
	SubState      string
	UnitFileState string
	FragmentPath  string
	MainPID       int
	Memory        uint64 // bytes, 0 = unknown
	Since         time.Time
	NRestarts     int
	NeedReload    bool
	ExecPath      string   // executable of the first ExecStart= command
	DropIns       []string // drop-in files (*.conf)
	EnvFiles      []string // EnvironmentFile= entries

	// The main process's last run, for spotting programs that exit right
	// after starting (see QuickExit).
	Type       string
	ExitCode   int           // ExecMainCode: 1 exited, 2 killed, 3 dumped core; 0 = hasn't exited
	ExitStatus int           // the exit status, or the signal number when killed
	RunStarted time.Time     // when the last main process started
	RunTime    time.Duration // how long it ran (0 = unknown)
	SelfExit   bool          // it ended on its own, not because the unit was stopped

	Result  string    // how the last run ended: "success", "exit-code", "timeout"…
	Changed time.Time // when the unit got into its current state

	TriggeredBy []string // the timers, sockets and paths that start it

	// Of a timer: the unit it starts, when, how much later at most (systemd
	// picks a random moment; "" for none), and whether it makes up for runs
	// missed while the computer was off.
	Activates   string
	Schedule    []string
	RandomDelay string
	Persistent  bool
}

var showProps = "Id,Description,LoadState,ActiveState,SubState,UnitFileState,FragmentPath,MainPID,MemoryCurrent,ActiveEnterTimestamp,NRestarts,NeedDaemonReload,ExecStart,DropInPaths,EnvironmentFiles," +
	"Type,ExecMainCode,ExecMainStatus,ExecMainStartTimestamp,ExecMainStartTimestampMonotonic,ExecMainExitTimestampMonotonic,ActiveExitTimestampMonotonic,Result,StateChangeTimestamp," +
	"TriggeredBy,Unit,TimersCalendar,TimersMonotonic,RandomizedDelayUSec,Persistent"

// QuickExitAfter is how soon after starting an exit counts as "right away".
const QuickExitAfter = 5 * time.Second

// QuickExitKind tells how a service whose program exited right away ended.
type QuickExitKind int

const (
	NoQuickExit    QuickExitKind = iota
	CleanQuickExit               // status 0: probably not a long-running program
	CrashQuickExit               // non-zero status or a signal: a service failing at startup
)

// QuickExit reports whether the service isn't running because its program
// exited on its own within QuickExitAfter of starting. Oneshot units are
// meant to exit and never count; neither does stopping a service by hand.
func (st Status) QuickExit() QuickExitKind {
	switch {
	case st.Type == "oneshot", st.MainPID > 0, st.ActiveState == "active",
		!st.SelfExit, st.RunTime <= 0, st.RunTime >= QuickExitAfter:
		return NoQuickExit
	case st.ExitCode == 1 && st.ExitStatus == 0:
		return CleanQuickExit
	}
	return CrashQuickExit
}

// setLastRun fills RunTime and SelfExit from monotonic timestamps (µs). On a
// stop the unit leaves the active state before its process exits; when the
// process exits by itself, the unit leaves it afterwards.
func (st *Status) setLastRun(start, exit, activeExit int64) {
	if start > 0 && exit > start {
		st.RunTime = time.Duration(exit-start) * time.Microsecond
		st.SelfExit = activeExit >= exit
	}
}

// parseExecPath extracts the executable from an ExecStart property value,
// e.g. "{ path=/usr/bin/foo ; argv[]=/usr/bin/foo -x ; ... }".
func parseExecPath(v string) string {
	i := strings.Index(v, "path=")
	if i < 0 {
		return ""
	}
	rest := v[i+len("path="):]
	if j := strings.Index(rest, " ;"); j >= 0 {
		rest = rest[:j]
	}
	return strings.TrimSpace(rest)
}

// parseEnvFile strips the " (ignore_errors=...)" suffix of an
// EnvironmentFiles property value.
func parseEnvFile(v string) string {
	if i := strings.LastIndex(v, " (ignore_errors="); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}

// parseUnixTime reads a timestamp property as --timestamp=unix prints it
// ("@1798229091"); it's zero for none.
func parseUnixTime(v string) time.Time {
	if n, err := strconv.ParseInt(strings.TrimPrefix(v, "@"), 10, 64); err == nil && n > 0 {
		return time.Unix(n, 0)
	}
	return time.Time{}
}

// ShowTimeout bounds one systemctl show; normally it takes milliseconds.
const ShowTimeout = 15 * time.Second

// Show fetches the status of several units of one scope in a single call.
func Show(scope config.Scope, units []string) (map[string]Status, error) {
	res := map[string]Status{}
	if len(units) == 0 {
		return res, nil
	}
	args := append(scopeArgs(scope), append([]string{"show", "--timestamp=unix", "-p", showProps, "--"}, units...)...)
	// Bounded: the TUI's refresh and the daemon's main loop wait for it.
	ctx, cancel := context.WithTimeout(context.Background(), ShowTimeout)
	defer cancel()
	out, err := run(exec.CommandContext(ctx, "systemctl", args...))
	if err != nil && out == "" {
		return res, err
	}
	blocks := strings.Split(strings.TrimRight(out, "\n"), "\n\n")
	for i, blk := range blocks {
		if i >= len(units) {
			break
		}
		st := Status{Unit: units[i]}
		var start, exit, activeExit int64
		calendars := 0
		for _, line := range strings.Split(blk, "\n") {
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			switch k {
			case "Description":
				st.Description = v
			case "LoadState":
				st.LoadState = v
			case "ActiveState":
				st.ActiveState = v
			case "SubState":
				st.SubState = v
			case "UnitFileState":
				st.UnitFileState = v
			case "FragmentPath":
				st.FragmentPath = v
			case "MainPID":
				st.MainPID, _ = strconv.Atoi(v)
			case "MemoryCurrent":
				if n, err := strconv.ParseUint(v, 10, 64); err == nil && n != ^uint64(0) {
					st.Memory = n
				}
			case "ActiveEnterTimestamp":
				st.Since = parseUnixTime(v)
			case "StateChangeTimestamp":
				st.Changed = parseUnixTime(v)
			case "Result":
				st.Result = v
			case "TriggeredBy":
				st.TriggeredBy = strings.Fields(v)
			case "Unit":
				st.Activates = v
			case "TimersCalendar", "TimersMonotonic":
				// What repeats comes first: OnCalendar=, then OnUnitActiveSec=.
				switch s := parseSchedule(v); {
				case s == "":
				case k == "TimersCalendar":
					st.Schedule = slices.Insert(st.Schedule, calendars, s)
					calendars++
				case strings.HasPrefix(s, "every "):
					st.Schedule = slices.Insert(st.Schedule, calendars, s)
				default:
					st.Schedule = append(st.Schedule, s)
				}
			case "RandomizedDelayUSec":
				if v != "0" {
					st.RandomDelay = v
				}
			case "Persistent":
				st.Persistent = v == "yes"
			case "NRestarts":
				st.NRestarts, _ = strconv.Atoi(v)
			case "NeedDaemonReload":
				st.NeedReload = v == "yes"
			case "ExecStart":
				if st.ExecPath == "" {
					st.ExecPath = parseExecPath(v)
				}
			case "DropInPaths":
				st.DropIns = strings.Fields(v)
			case "EnvironmentFiles":
				if f := parseEnvFile(v); f != "" {
					st.EnvFiles = append(st.EnvFiles, f)
				}
			case "Type":
				st.Type = v
			case "ExecMainCode":
				st.ExitCode, _ = strconv.Atoi(v)
			case "ExecMainStatus":
				st.ExitStatus, _ = strconv.Atoi(v)
			case "ExecMainStartTimestamp":
				st.RunStarted = parseUnixTime(v)
			case "ExecMainStartTimestampMonotonic":
				start, _ = strconv.ParseInt(v, 10, 64)
			case "ExecMainExitTimestampMonotonic":
				exit, _ = strconv.ParseInt(v, 10, 64)
			case "ActiveExitTimestampMonotonic":
				activeExit, _ = strconv.ParseInt(v, 10, 64)
			}
		}
		st.setLastRun(start, exit, activeExit)
		res[units[i]] = st
	}
	return res, nil
}

// ShowServices fetches the status of services of both scopes, keyed by
// Service.Key. The error is the first one a scope gave.
func ShowServices(svcs []config.Service) (map[string]Status, error) {
	by := map[config.Scope][]string{}
	for _, s := range svcs {
		by[s.Scope] = append(by[s.Scope], s.Unit)
	}
	// One systemctl per scope, run side by side.
	type result struct {
		scope config.Scope
		m     map[string]Status
		err   error
	}
	ch := make(chan result, len(by))
	for sc, units := range by {
		go func() {
			m, err := Show(sc, units)
			ch <- result{sc, m, err}
		}()
	}
	results := map[config.Scope]result{}
	for range by {
		r := <-ch
		results[r.scope] = r
	}
	res := map[string]Status{}
	var firstErr error
	for _, sc := range []config.Scope{config.System, config.User} { // a stable "first" error
		r := results[sc]
		if r.err != nil && firstErr == nil {
			firstErr = r.err
		}
		for u, st := range r.m {
			res[config.Service{Unit: u, Scope: sc}.Key()] = st
		}
	}
	return res, firstErr
}

// DetectScope guesses whether a unit lives in the system or user manager.
func DetectScope(unit string) (config.Scope, bool) {
	for _, sc := range []config.Scope{config.System, config.User} {
		m, err := Show(sc, []string{unit})
		if err == nil && m[unit].LoadState == "loaded" {
			return sc, true
		}
	}
	return config.System, false
}

// IsActive returns the is-active state string for a unit.
func IsActive(scope config.Scope, unit string) string {
	out, _ := run(Systemctl(scope, "is-active", unit))
	return strings.TrimSpace(out)
}

type UnitEntry struct {
	Unit        string
	Scope       config.Scope
	FileState   string
	ActiveState string
	SubState    string
	Description string
}

// ListAll lists every service unit (files + loaded instances) for a scope.
func ListAll(scope config.Scope) ([]UnitEntry, error) {
	byName := map[string]*UnitEntry{}
	get := func(name string) *UnitEntry {
		e, ok := byName[name]
		if !ok {
			e = &UnitEntry{Unit: name, Scope: scope}
			byName[name] = e
		}
		return e
	}
	// A pattern, not --type=service: systemd filters a pattern itself, while
	// --type makes it send every unit file (about 40% slower on a desktop).
	out, err := run(Systemctl(scope, "list-unit-files", "--no-legend", "--plain", "--no-pager", "--", "*.service"))
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || strings.HasSuffix(f[0], "@.service") {
			continue
		}
		get(f[0]).FileState = f[1]
	}
	out, _ = run(Systemctl(scope, "list-units", "--type=service", "--all", "--no-legend", "--plain", "--no-pager"))
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[1] == "not-found" {
			continue
		}
		e := get(f[0])
		e.ActiveState, e.SubState = f[2], f[3]
		if len(f) > 4 {
			e.Description = strings.Join(f[4:], " ")
		}
	}
	res := make([]UnitEntry, 0, len(byName))
	for _, e := range byName {
		res = append(res, *e)
	}
	sort.Slice(res, func(i, j int) bool { return strings.ToLower(res[i].Unit) < strings.ToLower(res[j].Unit) })
	return res, nil
}

// Failed is a unit that has failed, of any type.
type Failed struct {
	Scope config.Scope
	Status
}

// ListFailed lists the failed units of both scopes, the latest first. The
// error is the first one a scope gave.
func ListFailed() ([]Failed, error) {
	type result struct {
		units []Failed
		err   error
	}
	list := func(sc config.Scope) (r result) {
		ctx, cancel := context.WithTimeout(context.Background(), ShowTimeout)
		defer cancel()
		out, err := run(exec.CommandContext(ctx, "systemctl", append(scopeArgs(sc), "list-units", "--state=failed", "--no-legend", "--plain", "--no-pager")...))
		if err != nil {
			return result{err: err}
		}
		var names []string
		for _, line := range strings.Split(out, "\n") {
			if f := strings.Fields(line); len(f) > 0 {
				names = append(names, f[0])
			}
		}
		sts, err := Show(sc, names)
		for _, n := range names {
			if st := sts[n]; st.ActiveState == "failed" { // not reset or restarted meanwhile
				r.units = append(r.units, Failed{sc, st})
			}
		}
		r.err = err
		return r
	}
	user := make(chan result, 1)
	go func() { user <- list(config.User) }()
	sys, usr := list(config.System), <-user
	all := append(sys.units, usr.units...)
	sort.SliceStable(all, func(i, j int) bool {
		if !all[i].Changed.Equal(all[j].Changed) {
			return all[i].Changed.After(all[j].Changed)
		}
		return all[i].Unit < all[j].Unit
	})
	return all, cmp.Or(sys.err, usr.err)
}

// Verify checks a unit's files, drop-ins included, without loading them, and
// returns the problems found (nil for none).
func Verify(scope config.Scope, unit string) (problems []string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), ShowTimeout)
	defer cancel()
	args := append(scopeArgs(scope), "verify", "--man=no", "--recursive-errors=no", "--", unit)
	out, err := exec.CommandContext(ctx, "systemd-analyze", args...).CombinedOutput()
	for _, l := range strings.Split(string(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			problems = append(problems, l)
		}
	}
	if len(problems) > 0 {
		return problems, nil // it also exits with 1 for some of them
	}
	return nil, err
}

// IsRunning reports whether an ActiveState means the unit is up or on its
// way up (so the TUI's s stops it and Edit Service offers "Restart now").
func IsRunning(activeState string) bool {
	switch activeState {
	case "active", "activating", "reloading":
		return true
	}
	return false
}
