package tui

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"serviceman/internal/config"
	"serviceman/internal/health"
	"serviceman/internal/systemd"
	"serviceman/internal/whodis"
)

// manageModel has a systemctl that writes down what it's told to do, a line a
// call (not what it's asked to show).
func manageModel(t *testing.T) (m *Model, calls func() string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "calls")
	fakeBins(t, map[string]string{"systemctl": `case "$*" in *show*|*list-units*) ;; *) echo "$*" >> ` + log + `;; esac`, "sudo": `[ "$1" = -n ] && shift; exec "$@"`})
	m = screensModel(t)
	m.infoCache = &whodis.Cache{}
	m.cfg.Services = append(m.cfg.Services, config.Service{Unit: "ssh.service", Scope: config.System})
	return m, func() string {
		b, _ := os.ReadFile(log)
		os.Remove(log)
		return strings.TrimSpace(string(b))
	}
}

// finish runs a command, and the ones that follow from its result, until one
// has another kind of result.
func finish(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	for cmd != nil {
		done, ok := cmd().(actionDoneMsg)
		if !ok {
			return
		}
		if done.err != nil {
			t.Errorf("%s: %v", done.desc, done.err)
			return
		}
		if cmd = nil; done.after != nil {
			cmd = done.after(m)
		}
	}
}

func TestParseSignal(t *testing.T) {
	for in, want := range map[string]string{"HUP": "HUP", " sigusr1 ": "USR1", "9": "KILL", "15": "TERM", "": "", "0": "", "99": "", "NOPE": "", "HUP; reboot": "", "-9": ""} {
		if got := parseSignal(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestSendSignal(t *testing.T) {
	m, calls := manageModel(t)
	web := m.cfg.Services[0]
	if m.sendSignal(web); m.prompt != nil || !strings.Contains(m.msg, "isn't running") {
		t.Errorf("a stopped service: %q", m.msg)
	}
	m.status[web.Key()] = systemd.Status{ActiveState: "active"}
	m.sendSignal(web)
	if cmd := typeText(m, "nope"); cmd != nil || !m.msgErr {
		t.Errorf("a bad signal: %q", m.msg)
	}
	m.sendSignal(web)
	finish(t, m, typeText(m, "sighup"))
	if got := calls(); got != "--user kill --kill-whom=main --signal=HUP -- web.service" {
		t.Errorf("systemctl %s", got)
	}
}

func TestMask(t *testing.T) {
	m, calls := manageModel(t)
	web, ssh := m.cfg.Services[0], m.cfg.Services[1]
	m.status[web.Key()] = systemd.Status{ActiveState: "active", FragmentPath: filepath.Join(systemd.UserUnitDir(), "web.service")}
	if cmd := m.mask(web); cmd != nil || !m.msgErr || !strings.Contains(m.msg, "its own file is in") {
		t.Errorf("a unit made here: %q", m.msg)
	}
	m.status[web.Key()] = systemd.Status{ActiveState: "active", FragmentPath: "/usr/lib/systemd/user/web.service"}
	finish(t, m, m.mask(web))
	if got := calls(); got != "--user mask -- web.service" || !strings.Contains(m.msg, "still runs until it's stopped") {
		t.Errorf("systemctl %s; %q", got, m.msg)
	}
	if cmd := m.unmask(ssh); cmd != nil || !strings.Contains(m.msg, "isn't masked") {
		t.Errorf("unmask: %q", m.msg)
	}
	m.status[ssh.Key()] = systemd.Status{UnitFileState: "masked"}
	if cmd := m.mask(ssh); cmd != nil || !strings.Contains(m.msg, "already") {
		t.Errorf("mask twice: %q", m.msg)
	}
	finish(t, m, m.unmask(ssh))
	if got := calls(); got != "unmask -- ssh.service" {
		t.Errorf("systemctl %s", got)
	}
}

func TestRemoveOverrides(t *testing.T) {
	m, calls := manageModel(t)
	web := m.cfg.Services[0]
	conf := os.Getenv("XDG_CONFIG_HOME")
	file := func(p string) string {
		p = filepath.Join(conf, "systemd", p)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("[Service]\n"), 0o644)
		return p
	}
	unit, env, mem := file("user/web.service"), file("user/web.service.d/env.conf"), file("user.control/web.service.d/50-MemoryMax.conf")
	shared, vendor := file("user/service.d/all.conf"), "/usr/lib/systemd/user/web.service.d/v.conf"
	m.status[web.Key()] = systemd.Status{FragmentPath: unit, DropIns: []string{shared, vendor}}
	if m.removeOverrides(web); m.prompt != nil || !strings.Contains(m.msg, "no overrides") {
		t.Fatalf("only files that aren't its own: %q", m.msg)
	}
	m.status[web.Key()] = systemd.Status{FragmentPath: unit, DropIns: []string{shared, vendor, env, mem}}
	m.removeOverrides(web)
	if q := m.prompt.label; !strings.Contains(q, "Delete 2 override files of web.service: env.conf, 50-MemoryMax.conf?") {
		t.Errorf("the question: %q", q)
	}
	if cmd := typeText(m, "no"); cmd != nil {
		t.Error("no deletes them")
	}
	m.removeOverrides(web)
	finish(t, m, typeText(m, "yes"))
	for p, want := range map[string]bool{unit: true, shared: true, env: false, mem: false, filepath.Dir(env): false, filepath.Dir(mem): false} {
		if _, err := os.Stat(p); (err == nil) != want {
			t.Errorf("%s is there: %v", p, err == nil)
		}
	}
	if got := calls(); got != "--user daemon-reload" {
		t.Errorf("systemctl %s", got)
	}
	if m.removeOverrides(m.cfg.Services[1]); m.prompt != nil || !m.msgErr {
		t.Error("a system service")
	}
}

func TestRestartFailed(t *testing.T) {
	m, calls := manageModel(t)
	m.cfg.Services = append(m.cfg.Services, config.Service{Unit: "db.service", Scope: config.User})
	if cmd := m.restartFailed(); cmd != nil || !strings.Contains(m.msg, "No tracked service has failed") {
		t.Errorf("none: %q", m.msg)
	}
	for _, s := range m.cfg.Services {
		m.status[s.Key()] = systemd.Status{ActiveState: "failed"}
	}
	finish(t, m, m.restartFailed())
	if got, want := calls(), "--user reset-failed -- web.service db.service\n--user restart -- web.service db.service\nreset-failed -- ssh.service\nrestart -- ssh.service"; got != want {
		t.Errorf("systemctl:\n%s\nwant:\n%s", got, want)
	}
	m.status["user/web.service"], m.status["user/db.service"] = systemd.Status{ActiveState: "active"}, systemd.Status{}
	finish(t, m, m.restartFailed())
	if got := calls(); strings.Contains(got, "--user") || !strings.Contains(got, "restart -- ssh.service") {
		t.Errorf("only the system one: %s", got)
	}
}

func TestCheckHealth(t *testing.T) {
	m, _ := manageModel(t)
	code := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
	defer srv.Close()
	svc := m.cfg.Services[0]
	if cmd := m.checkHealth(svc); cmd != nil || !m.msgErr {
		t.Errorf("no URL: %q", m.msg)
	}
	svc.URL = srv.URL
	for c, want := range map[int]string{200: "is healthy: 200 in", 404: "answers, but not as expected: 404", 502: "is down: answered 502 Bad Gateway."} {
		code = c
		msg := m.checkHealth(svc)().(checkedMsg)
		a := msg.answer
		m.Update(msg)
		if got := m.health[svc.Key()].Code; got != c || !strings.Contains(m.msg, want) {
			t.Errorf("%d: the column has %d, the bottom line %q", c, got, m.msg)
		}
		if a.bad != (c != 200) || !strings.Contains(a.lines[0], want) || a.lines[1] != "Asked "+srv.URL {
			t.Errorf("%d: %+v", c, a)
		}
	}
	for want, a := range map[string]answerMsg{
		"doesn't know its program": healthAnswer(svc, health.Result{}, false),
		"doesn't answer whodis":    healthAnswer(svc, health.Result{Note: "no info"}, true),
		"no port yet":              healthAnswer(svc, health.Result{Note: "no port"}, true),
		"is down: it broke":        healthAnswer(svc, health.Result{Err: errors.New("it broke"), Dur: time.Second}, true),
	} {
		if !a.bad || !strings.Contains(a.lines[0], want) {
			t.Errorf("want %q: %+v", want, a)
		}
	}
}

func TestCopyURL(t *testing.T) {
	m, _ := manageModel(t)
	copied := ""
	defer func(f func(string)) { copyText = f }(copyText)
	copyText = func(s string) { copied = s }
	svc := m.cfg.Services[0]
	if m.copyURL(svc); copied != "" || !m.msgErr {
		t.Errorf("no URL: copied %q, %q", copied, m.msg)
	}
	svc.URL = "http://localhost:8080/health"
	if m.copyURL(svc); copied != svc.URL || !strings.Contains(m.msg, "Copied http://localhost:8080/health") {
		t.Errorf("copied %q, %q", copied, m.msg)
	}
}

func TestEditConfig(t *testing.T) {
	m, _ := manageModel(t)
	if err := m.cfg.Save(); err != nil {
		t.Fatal(err)
	}
	m.cfg.Editor, m.cursor = "myedit", 1
	ex := m.editConfig()().(execMsg)
	if !strings.Contains(strings.Join(ex.cmd.Env, "\n"), "SERVICEMAN_FILE="+config.Path()) {
		t.Error("it opens another file")
	}
	os.WriteFile(config.Path(), []byte(`{"services": [`), 0o644)
	if ex.after(m); !m.msgErr || !strings.Contains(m.msg, "has a mistake") || len(m.cfg.Services) != 2 {
		t.Errorf("a mistake: %q", m.msg)
	}
	if _, err := config.Update(func(*config.Config) {}); err == nil {
		t.Error("a file with a mistake is overwritten")
	}
	os.WriteFile(config.Path(), []byte(`{"version": 1, "services": [{"unit": "new.service", "scope": "user"}]}`), 0o644)
	if ex.after(m); m.msgErr || len(m.cfg.Services) != 1 || m.cursor != 0 {
		t.Errorf("the new config: %q, %v, cursor %d", m.msg, m.cfg.Services, m.cursor)
	}
}
