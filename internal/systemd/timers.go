package systemd

import (
	"cmp"
	"context"
	"encoding/json"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"serviceman/internal/config"
)

// Timer is a systemd timer and the unit it starts.
type Timer struct {
	Scope      config.Scope
	Unit       string
	Activates  string    // the unit it starts, usually the service of the same name
	Next, Last time.Time // zero for none
	// Only from ListTimers(true):
	Status  Status // the timer's own
	Service Status // of the unit it starts
}

// On reports whether the timer is started: it runs its unit when it's due.
func (t Timer) On() bool { return t.Status.ActiveState == "active" }

// LastRun is when the unit it starts last ran, by this timer or by hand
// (zero for never).
func (t Timer) LastRun() time.Time {
	if t.Service.RunStarted.After(t.Last) {
		return t.Service.RunStarted
	}
	return t.Last
}

// ListTimers lists the timers of both scopes, by when they run next. Without
// all, they are the ones systemd has loaded, with only their times; with all,
// also the ones that are off, and the units' status. The error is the first
// one a scope gave.
func ListTimers(all bool) ([]Timer, error) {
	type result struct {
		timers []Timer
		err    error
	}
	user := make(chan result, 1)
	go func() {
		t, err := listTimers(config.User, all)
		user <- result{t, err}
	}()
	sys, err := listTimers(config.System, all)
	usr := <-user
	timers := append(sys, usr.timers...)
	slices.SortStableFunc(timers, func(a, b Timer) int {
		return cmp.Or(rank(a)-rank(b), a.Next.Compare(b.Next), strings.Compare(a.Unit, b.Unit))
	})
	return timers, cmp.Or(err, usr.err)
}

// rank puts the timers with a next run first, then the other ones that are
// on, then the ones that are off.
func rank(t Timer) int {
	switch {
	case !t.Next.IsZero():
		return 0
	case t.On():
		return 1
	}
	return 2
}

func listTimers(scope config.Scope, all bool) ([]Timer, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ShowTimeout)
	defer cancel()
	ctl := func(args ...string) (string, error) {
		return run(exec.CommandContext(ctx, "systemctl", append(scopeArgs(scope), args...)...))
	}
	out, err := ctl("list-timers", "--all", "--output=json", "--no-pager")
	if err != nil {
		return nil, err
	}
	var list []struct {
		Unit, Activates string
		Next, Last      int64 // µs; null for none
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, err
	}
	var timers []Timer
	units := []string{}
	for _, l := range list {
		timers = append(timers, Timer{Scope: scope, Unit: l.Unit, Activates: l.Activates, Next: microTime(l.Next), Last: microTime(l.Last)})
		units = append(units, l.Unit)
	}
	if !all {
		return timers, nil
	}

	out, err = ctl("list-unit-files", "--no-legend", "--plain", "--no-pager", "--", "*.timer")
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasSuffix(f[0], "@.timer") || slices.Contains(units, f[0]) {
			continue
		}
		timers = append(timers, Timer{Scope: scope, Unit: f[0]})
		units = append(units, f[0])
	}
	for _, t := range timers {
		if t.Activates != "" && !slices.Contains(units, t.Activates) {
			units = append(units, t.Activates)
		}
	}
	sts, showErr := Show(scope, units)
	// What the timers that are off would start is known only now.
	var rest []string
	for i := range timers {
		t := &timers[i]
		t.Status = sts[t.Unit]
		t.Activates = cmp.Or(t.Activates, t.Status.Activates)
		if t.Activates != "" && !slices.Contains(units, t.Activates) && !slices.Contains(rest, t.Activates) {
			rest = append(rest, t.Activates)
		}
	}
	more, moreErr := Show(scope, rest)
	for i := range timers {
		t := &timers[i]
		if st, ok := sts[t.Activates]; ok {
			t.Service = st
		} else {
			t.Service = more[t.Activates]
		}
	}
	return timers, cmp.Or(err, showErr, moreErr)
}

func microTime(us int64) time.Time {
	if us <= 0 {
		return time.Time{}
	}
	return time.UnixMicro(us)
}

// TimerCmds turns a timer on or off, now and for the next times the system
// starts. A timer that systemd can't enable, such as one started by another
// unit, is only started or stopped.
func TimerCmds(t Timer, on bool) (quick, interactive *exec.Cmd) {
	verb := map[bool]string{true: "start", false: "stop"}[on]
	switch t.Status.UnitFileState {
	case "enabled", "disabled", "enabled-runtime", "linked", "linked-runtime", "indirect":
		verb = map[bool]string{true: "enable --now", false: "disable --now"}[on]
	}
	return ActionCmds(t.Scope, verb, t.Unit)
}

// ------------------------------------------------------------------ schedule

var (
	reCalendar  = regexp.MustCompile(`OnCalendar=(.*?) ; next_elapse=`)
	reMonotonic = regexp.MustCompile(`(On\w+?)U?Sec=(\S.*?) ; next_elapse=`)
	reAtTime    = regexp.MustCompile(`^(?:(\S+) )?\*-\*-(\*|\d\d) (\d\d:\d\d):00$`)
	reEvery     = regexp.MustCompile(`^\*-\*-\* \*:00/(\d+):00$`)
)

// parseSchedule reads a TimersCalendar= or TimersMonotonic= property, e.g.
// "{ OnCalendar=*-*-* 00:00:00 ; next_elapse=@1798243200 }", as words.
func parseSchedule(v string) string {
	if m := reCalendar.FindStringSubmatch(v); m != nil {
		return calendarWords(m[1])
	}
	m := reMonotonic.FindStringSubmatch(strings.Replace(v, "USec=", "Sec=", 1))
	if m == nil {
		return ""
	}
	switch m[1] {
	case "OnUnitActive":
		return "every " + m[2]
	case "OnUnitInactive":
		return m[2] + " after each run ends"
	case "OnBoot":
		return m[2] + " after boot"
	case "OnStartup":
		return m[2] + " after systemd starts"
	case "OnActive":
		return m[2] + " after the timer starts"
	}
	return m[1] + "Sec=" + m[2]
}

// calendarWords puts the usual calendar expressions, as systemd normalizes
// them, in words. The others stay as they are.
func calendarWords(c string) string {
	switch c {
	case "*-*-* *:*:00":
		return "every minute"
	case "*-*-* *:00:00":
		return "every hour"
	}
	if m := reEvery.FindStringSubmatch(c); m != nil {
		return "every " + strings.TrimPrefix(m[1], "0") + " min"
	}
	if m := reAtTime.FindStringSubmatch(c); m != nil {
		days, day, at := m[1], m[2], m[3]
		switch {
		case days == "" && day == "*":
			return "every day at " + at
		case day == "*":
			return days + " at " + at
		case days == "":
			return "day " + strings.TrimPrefix(day, "0") + " of the month at " + at
		}
	}
	return c
}
