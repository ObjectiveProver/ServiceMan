package systemd

import (
	"os"
	"strings"
	"testing"
	"time"

	"serviceman/internal/config"
)

func TestParseSchedule(t *testing.T) {
	for v, want := range map[string]string{
		"{ OnCalendar=*-*-* 00:00:00 ; next_elapse=@1798243200 }":            "every day at 00:00",
		"{ OnCalendar=Mon *-*-* 03:00:00 ; next_elapse=(null) }":             "Mon at 03:00",
		"{ OnCalendar=Mon..Fri *-*-* 09:30:00 ; next_elapse=@1 }":            "Mon..Fri at 09:30",
		"{ OnCalendar=*-*-01 00:00:00 ; next_elapse=@1 }":                    "day 1 of the month at 00:00",
		"{ OnCalendar=*-*-* *:00:00 ; next_elapse=@1 }":                      "every hour",
		"{ OnCalendar=*-*-* *:*:00 ; next_elapse=@1 }":                       "every minute",
		"{ OnCalendar=*-*-* *:00/10:00 ; next_elapse=@1 }":                   "every 10 min",
		"{ OnCalendar=*-*-* *:05/15:00 ; next_elapse=@1 }":                   "*-*-* *:05/15:00",
		"{ OnCalendar=*-*-* 06,18:00:00 ; next_elapse=@1 }":                  "*-*-* 06,18:00:00",
		"{ OnCalendar=Sat *-*-01..07 04:00:00 ; next_elapse=@1 }":            "Sat *-*-01..07 04:00:00",
		"{ OnCalendar=*-*-* 03:30:15 ; next_elapse=@1 }":                     "*-*-* 03:30:15",
		"{ OnUnitActiveUSec=1h 30min ; next_elapse=4d 2h 22min 16.539170s }": "every 1h 30min",
		"{ OnUnitInactiveUSec=5min ; next_elapse=0 }":                        "5min after each run ends",
		"{ OnBootUSec=15min ; next_elapse=15min }":                           "15min after boot",
		"{ OnStartupUSec=1min ; next_elapse=15min }":                         "1min after systemd starts",
		"{ OnActiveUSec=1s ; next_elapse=4d 1h 22min 16.437393s }":           "1s after the timer starts",
		"": "",
	} {
		if got := parseSchedule(v); got != want {
			t.Errorf("%s: %q, want %q", v, got, want)
		}
	}
}

// Timers of both scopes, with the ones that are off and the status of what
// they start; the next to run comes first.
func TestListTimers(t *testing.T) {
	log := fakeBin(t, "systemctl", `case "$*" in
"--user list-timers"*) echo '[{"next":1798243200000000,"left":1,"last":1798229848347835,"passed":1,"unit":"backup.timer","activates":"backup.service"},{"next":null,"left":null,"last":null,"passed":null,"unit":"once.timer","activates":"backup.service"}]' ;;
"list-timers"*) echo '[{"next":1798230000000000,"left":1,"last":null,"passed":null,"unit":"trim.timer","activates":"trim.service"}]' ;;
"--user list-unit-files"*) printf 'backup.timer enabled enabled\nweekly.timer disabled enabled\ntpl@.timer static -\n' ;;
"--user show"*) printf 'ActiveState=active\nUnitFileState=enabled\nUnit=backup.service\nTimersMonotonic={ OnBootUSec=1min ; next_elapse=1min }\nTimersMonotonic={ OnUnitActiveUSec=6h ; next_elapse=1min }\nTimersCalendar={ OnCalendar=*-*-* 00:00:00 ; next_elapse=@1 }\nTimersCalendar={ OnCalendar=Mon *-*-* 05:00:00 ; next_elapse=@1 }\nRandomizedDelayUSec=1h 40min\nPersistent=yes\n\nActiveState=active\n\nActiveState=inactive\nUnitFileState=disabled\nUnit=weekly.service\n\nActiveState=failed\nResult=exit-code\nExecMainStatus=2\nTriggeredBy=backup.timer once.timer\n' ;;
"show"*) printf 'ActiveState=active\n\nActiveState=inactive\n' ;;
esac
`)
	timers, err := ListTimers(true)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tm := range timers {
		names = append(names, tm.Unit)
	}
	if got := strings.Join(names, " "); got != "trim.timer backup.timer once.timer weekly.timer" {
		t.Fatalf("timers: %s", got)
	}
	b := timers[1]
	if b.Scope != config.User || !b.On() || !b.Status.Persistent || strings.Join(b.Status.Schedule, ", ") != "every day at 00:00, Mon at 05:00, every 6h, 1min after boot" || b.Status.RandomDelay != "1h 40min" ||
		!b.Next.Equal(time.Unix(1798243200, 0)) || b.Service.ActiveState != "failed" || b.Service.ExitStatus != 2 || len(b.Service.TriggeredBy) != 2 {
		t.Errorf("backup.timer: %+v", b)
	}
	if o := timers[2]; !o.Next.IsZero() || !o.Last.IsZero() || !o.On() {
		t.Errorf("once.timer: %+v", o)
	}
	if w := timers[3]; w.On() || w.Activates != "weekly.service" {
		t.Errorf("weekly.timer: %+v", w)
	}

	// The services list needs the times only: one call per scope.
	os.Remove(log)
	if timers, err := ListTimers(false); err != nil || len(timers) != 3 {
		t.Errorf("times only: %d timers, %v", len(timers), err)
	}
	if args, _ := os.ReadFile(log); strings.Count(string(args), "\n") != 2 {
		t.Errorf("times only ran:\n%s", args)
	}
}

// The last run is the timer's, or a later one by hand.
func TestTimerLastRun(t *testing.T) {
	last := time.Unix(1798229848, 0)
	hour := last.Add(time.Hour)
	for name, c := range map[string]struct {
		service Status
		want    time.Time
	}{
		"nothing since boot": {Status{}, last},
		"the timer's":        {Status{RunStarted: last}, last},
		"by hand":            {Status{RunStarted: hour}, hour},
	} {
		if got := (Timer{Last: last, Service: c.service}).LastRun(); !got.Equal(c.want) {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

func TestTimerCmds(t *testing.T) {
	log := fakeBin(t, "systemctl", "")
	for state, want := range map[string]string{
		"disabled": "--user enable --now -- a.timer\n--user disable --now -- a.timer\n",
		"static":   "--user start -- a.timer\n--user stop -- a.timer\n",
	} {
		os.Remove(log)
		for _, on := range []bool{true, false} {
			q, _ := TimerCmds(Timer{Scope: config.User, Unit: "a.timer", Status: Status{UnitFileState: state}}, on)
			if _, err := RunQuick(q); err != nil {
				t.Fatal(err)
			}
		}
		if args, _ := os.ReadFile(log); string(args) != want {
			t.Errorf("%s: ran\n%swant\n%s", state, args, want)
		}
	}
}
