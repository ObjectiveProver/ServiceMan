package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"serviceman/internal/systemd"
)

func TestOverview(t *testing.T) {
	fakeBins(t, map[string]string{"systemctl": "exit 0", "journalctl": "exit 0"})
	m := screensModel(t)
	m.h = 60
	dir := t.TempDir()
	m.cfg.LogDir = dir
	svc := m.cfg.Services[0]
	os.WriteFile(m.cfg.LogPath(svc), make([]byte, 2048), 0o600)
	os.WriteFile(filepath.Join(dir, "web.env"), nil, 0o600)
	now := time.Now()
	m.nextRuns = map[string]nextRun{svc.Key(): {"web.timer", now.Add(90*time.Minute + time.Second)}}

	m.handleKey(keyCX)
	cmd := m.handleKey(runes("o"))
	if m.mode != modePager || cmd == nil || !strings.Contains(ansi.Strip(m.View()), "Loading…") {
		t.Fatalf("C-x o: mode=%v", m.mode)
	}
	p := m.pager
	if p.overview.read(p) != nil {
		t.Error("the service is read twice at a time")
	}
	d := systemd.Detail{
		Status: systemd.Status{Unit: svc.Unit, Description: "Web server", ActiveState: "active", SubState: "running", Since: now.Add(-3 * time.Hour), NRestarts: 2,
			UnitFileState: "enabled", FragmentPath: "/x/web.service", DropIns: []string{"/x/a.conf", "/x/b.conf"}, EnvFiles: []string{filepath.Join(dir, "none.env")}},
		Usage:    systemd.Usage{Memory: 12 << 20, MemoryPeak: 20 << 20, MemoryMax: 512 << 20, CPU: 200 * time.Second, Tasks: 7},
		Commands: []string{"/opt/web serve"}, EnvNames: []string{"A", "TOKEN"}, Replaced: true, WorkingDir: "/srv/web", DirOptional: true,
		Restart: "on-failure", RestartWait: "5s", StartLimit: 5, StartLimitEvery: "10s", Listening: []string{"tcp 127.0.0.1:80", "udp 0.0.0.0:53"},
		Needs: []string{"db.service"},
	}
	stop := foundStop{ok: true, stop: systemd.Stop{At: now.Add(-3 * time.Hour), Result: "exit-code", Code: 1, Status: 4, LastLine: "bye"}}
	m.Update(overviewMsg{p: p, detail: d, stop: stop, stopKey: "k"})
	view := ansi.Strip(m.View())
	for _, want := range []string{
		"Overview    web.service", "  web.service — Web server", "State          ● active/running for 3h, since", "restarted 2 times by systemd",
		"Last stop      web.service stopped 3h ago", "\n                 Its last line: bye", "At boot        Starts by itself (enabled)", "Timer          web.timer, next run in 1h 30m",
		"Command        /opt/web serve", "Its file was replaced", "Directory      /srv/web (if it exists)", "none.env (", "Variables      A, TOKEN",
		"If it stops    systemd starts it again after 5s if it failed, but gives up after 5 starts in 10s (Restart=on-failure)",
		"Listens on     tcp 127.0.0.1:80, udp 0.0.0.0:53", "Memory         12.0M, at most 20.0M  limit 512.0M", "CPU            3m 20s in all  limit none", "Tasks          7",
		"Overrides      /x/a.conf", "\n                 /x/b.conf", "user--web.service.log  2.0K", "Needs          db.service",
	} {
		if !strings.Contains(view, want) && !strings.Contains(strings.Join(strings.Fields(view), " "), strings.Join(strings.Fields(want), " ")) { // it may wrap
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, no := range []string{"User ", "Wants", "Loading"} {
		if strings.Contains(view, no) {
			t.Errorf("the page has %q", no)
		}
	}
	if t.Failed() {
		t.Log("\n" + view)
	}

	// A status refresh reads it again, and the place on the page stays.
	m.h = 20
	m.View()
	p.scroll(5)
	if m.Update(statusMsg{seq: m.refreshSeq}); !p.overview.reading {
		t.Error("a refresh doesn't read the service again")
	}
	m.Update(overviewMsg{p: p, detail: d, stop: stop, stopKey: "k"})
	if p.offset != 5 || p.overview.reading {
		t.Errorf("offset %d after a refresh, want 5", p.offset)
	}
	m.Update(overviewMsg{p: p, err: errors.New("no bus")})
	if view := ansi.Strip(m.View()); !strings.Contains(view, "no bus") {
		t.Errorf("an error isn't shown:\n%s", view)
	}
	m.handleKey(runes("q"))
	if m.mode != modeList {
		t.Errorf("q: mode=%v", m.mode)
	}
	m.Update(overviewMsg{p: p, detail: d}) // arrives late
}

// How the last run ended is looked up again only when the state changes.
func TestOverviewReadsJournalOnce(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	fakeBins(t, map[string]string{
		"systemctl":  "echo ActiveState=active; echo StateChangeTimestamp=@1798229141",
		"journalctl": "echo x >> " + log,
	})
	m := screensModel(t)
	m.openOverview(m.cfg.Services[0])
	p := m.pager
	count := func() int { b, _ := os.ReadFile(log); return strings.Count(string(b), "x") }
	p.overview.reading = false
	m.Update(p.overview.read(p)())
	n := count()
	m.Update(p.overview.read(p)())
	if n == 0 || count() != n {
		t.Errorf("journalctl ran %d times, then %d", n, count()-n)
	}
}
