package systemd

import (
	"slices"
	"strings"
	"testing"
	"time"

	"serviceman/internal/config"
)

var (
	webSvc = config.Service{Unit: "web.service", Scope: config.User}
	sshSvc = config.Service{Unit: "ssh.service", Scope: config.System}
)

func TestLogQueryCmd(t *testing.T) {
	for name, c := range map[string]struct {
		q       LogQuery
		live    bool
		want    []string
		without []string
	}{
		"plain":    {LogQuery{Services: []config.Service{webSvc}}, true, []string{"-n 1000 ", " -f", "--user-unit=web.service"}, []string{"--since", "--boot", "--unit="}},
		"two":      {LogQuery{Services: []config.Service{webSvc, sshSvc}}, true, []string{"--user-unit=web.service --unit=ssh.service"}, nil},
		"errors":   {LogQuery{Services: []config.Service{webSvc}, Level: LevelError}, true, []string{"-n 20000 ", " -f"}, nil},
		"since":    {LogQuery{Services: []config.Service{webSvc}, Since: "-1h", Boot: "0"}, true, []string{"-n 20000 ", " -f", "--since=-1h", "--boot=0"}, nil},
		"range":    {LogQuery{Services: []config.Service{webSvc}, Since: "-2h", Until: "-1h"}, false, []string{"--until=-1h"}, []string{" -f"}},
		"old boot": {LogQuery{Services: []config.Service{webSvc}, Boot: "-1"}, false, []string{"--boot=-1"}, []string{" -f"}},
	} {
		args := strings.Join(c.q.Cmd().Args, " ")
		for _, w := range c.want {
			if !strings.Contains(args, w) {
				t.Errorf("%s: %q lacks %q", name, args, w)
			}
		}
		for _, w := range c.without {
			if strings.Contains(args, w) {
				t.Errorf("%s: %q has %q", name, args, w)
			}
		}
		if c.q.Live() != c.live {
			t.Errorf("%s: live is %v", name, !c.live)
		}
	}
}

func TestParseTimeRange(t *testing.T) {
	for in, want := range map[string][2]string{
		"": {}, "1h": {"-1h", ""}, "1h 30min": {"-1h 30min", ""}, "3h..2h": {"-3h", "-2h"}, " 14:00 .. 15:00 ": {"14:00", "15:00"},
		"yesterday": {"yesterday", ""}, "2026-12-24 03:00": {"2026-12-24 03:00", ""}, "..1d": {"", "-1d"}, "1h ago": {"1h ago", ""},
	} {
		if since, until := ParseTimeRange(in); [2]string{since, until} != want {
			t.Errorf("%q: %q to %q, want %q", in, since, until, want)
		}
	}
}

func TestLogFormatter(t *testing.T) {
	at := time.Unix(1798229141, 0).Format(time.DateTime)
	msg := func(boot, text, prio, more string) string {
		return `{"__REALTIME_TIMESTAMP":"1798229141000000","_BOOT_ID":"` + boot + `","MESSAGE":` + text + `,"PRIORITY":"` + prio + `",` + more + `}`
	}
	const app = `"_PID":"12","SYSLOG_IDENTIFIER":"web","_SYSTEMD_USER_UNIT":"web.service","_SYSTEMD_UNIT":"user@1000.service"`
	in := []string{
		msg("a", `"listening"`, "6", app),
		msg("a", `"error: disk full\nat line 2\n"`, "6", app),
		msg("a", `"bad\u001b[31m news"`, "3", app),
		msg("b", `"warning: slow"`, "6", app),
		msg("b", `"Started ssh."`, "6", `"_PID":"1","SYSLOG_IDENTIFIER":"systemd","UNIT":"ssh.service","_SYSTEMD_UNIT":"init.scope"`),
		"Failed to parse timestamp: foo",
	}
	for name, c := range map[string]struct {
		q    LogQuery
		want []string
	}{
		"one service": {LogQuery{Services: []config.Service{webSvc}}, []string{
			at + " web[12]: listening", at + " web[12]: error: disk full", "    at line 2", at + " web[12] <ERR>: bad news",
			"—— The computer restarted ——", at + " web[12]: warning: slow", at + " systemd[1]: Started ssh.", "Failed to parse timestamp: foo"}},
		"warnings, two services": {LogQuery{Services: []config.Service{webSvc, sshSvc}, Level: LevelWarning}, []string{
			at + " web: error: disk full", "    at line 2", at + " web <ERR>: bad news",
			"—— The computer restarted ——", at + " web: warning: slow", "Failed to parse timestamp: foo"}},
		"errors": {LogQuery{Services: []config.Service{webSvc}, Level: LevelError}, []string{
			at + " web[12]: error: disk full", "    at line 2", at + " web[12] <ERR>: bad news", "Failed to parse timestamp: foo"}},
	} {
		f := NewLogFormatter(c.q)
		var got []string
		for _, l := range in {
			got = append(got, f.Lines(l)...)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s:\n%s\nwant\n%s", name, strings.Join(got, "\n"), strings.Join(c.want, "\n"))
		}
	}
	// The services' names line up, and long ones are cut.
	f := NewLogFormatter(LogQuery{Services: []config.Service{webSvc, {Unit: "a-service-with-quite-a-long-name.service", Scope: config.User}}})
	short := f.Lines(msg("a", `"x"`, "6", app))[0]
	long := f.Lines(msg("a", `"x"`, "6", `"_SYSTEMD_USER_UNIT":"a-service-with-quite-a-long-name.service"`))[0]
	if want := at + " web:                      x"; short != want || !strings.HasSuffix(long, " a-service-with-quite-a-…: x") {
		t.Errorf("%q\n%q", short, long)
	}
}
