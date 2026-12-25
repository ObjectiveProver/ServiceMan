package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"serviceman/internal/config"
	"serviceman/internal/systemd"
)

func resourcesModel(t *testing.T) *Model {
	t.Helper()
	fakeBins(t, map[string]string{"systemctl": "exit 0", "journalctl": "exit 0"})
	m := screensModel(t)
	m.cfg.Services = append(m.cfg.Services, config.Service{Unit: "db.service", Scope: config.User}, config.Service{Unit: "ssh.service", Scope: config.System}, config.Service{Unit: "off.service", Scope: config.User})
	return m
}

func TestResourcesScreen(t *testing.T) {
	m := resourcesModel(t)
	m.handleKey(keyCX)
	if cmd := m.handleKey(runes("r")); cmd == nil || m.mode != modeResources || !strings.Contains(ansi.Strip(m.View()), "Loading…") {
		t.Fatalf("C-x r: mode=%v", m.mode)
	}
	p := m.resources
	if p.read(m) != nil {
		t.Error("the numbers are read twice at a time")
	}
	at := time.Now()
	usage := func(web, db time.Duration) map[string]systemd.Usage {
		return map[string]systemd.Usage{
			"user/web.service":   {Memory: 95 << 20, MemoryPeak: 97 << 20, MemoryMax: 100 << 20, CPU: web, CPUQuota: 150, Tasks: 9},
			"user/db.service":    {Memory: 300 << 20, CPU: db, Tasks: 2},
			"system/ssh.service": {Memory: 5 << 20, CPU: time.Second},
		}
	}
	m.Update(resourcesMsg{p: p, usage: usage(10*time.Second, 10*time.Second), at: at, computer: "2.0G of 4.0G memory used"})
	if view := ansi.Strip(m.View()); !strings.Contains(view, "4 services: 400.0M, 0% CPU") || !strings.Contains(view, "▸ web.service") {
		t.Errorf("the first look:\n%s", view)
	}
	m.Update(resourcesMsg{p: p, usage: usage(11*time.Second, 10*time.Second+50*time.Millisecond), at: at.Add(2 * time.Second), computer: "2.0G of 4.0G memory used"})
	view := ansi.Strip(m.View())
	for _, want := range []string{
		"2.0G of 4.0G memory used", "MEMORY ▾",
		"  db.service   user   300.0M    -         -         2.5%",
		"▸ web.service  user   95.0M     97.0M     100.0M    50.0%      150%      9",
		"  ssh.service  sys    5.0M", "  off.service  user   -         -         -         -",
		"It uses 95.0M of memory, and 97.0M at most since it started. Its limit is 100.0M (95% used)",
		"It has used 11s of CPU time since it started. Its limit is 150% of one CPU",
	} {
		if !strings.Contains(strings.Join(strings.Fields(view), " "), strings.Join(strings.Fields(want), " ")) {
			t.Errorf("the screen lacks %q:\n%s", want, view)
		}
	}
	if n := len(strings.Split(view, "\n")); n != m.h {
		t.Errorf("%d lines, want %d", n, m.h)
	}
	order := func() string {
		var out []string
		for _, s := range p.rows(m) {
			out = append(out, strings.TrimSuffix(s.Unit, ".service"))
		}
		return strings.Join(out, " ")
	}
	for _, want := range []string{"db web ssh off", "web db ssh off", "web db ssh off"} {
		if got := order(); got != want {
			t.Errorf("sorted by %s: %s, want %s", resourceSorts[p.sort], got, want)
		}
		m.handleKey(runes("s"))
	}
	// It started again: its CPU time began at 0, which isn't a negative use.
	m.Update(resourcesMsg{p: p, usage: usage(time.Second, 10*time.Second), at: at.Add(4 * time.Second)})
	if c, ok := p.cpu["user/web.service"]; ok {
		t.Errorf("after a restart: %v%%", c)
	}
	// Moving goes by the order on screen.
	m.handleKey(keyCN)
	if p.sel != "system/ssh.service" {
		t.Errorf("C-n: %s", p.sel)
	}
	m.handleKey(runes("m"))
	if !strings.Contains(m.msg, "system service") {
		t.Errorf("m on a system service: %q", m.msg)
	}
	m.handleKey(keyEnter)
	if m.mode != modePager || m.pager.title != "Overview" {
		t.Fatalf("RET: mode=%v", m.mode)
	}
	m.handleKey(runes("q"))
	if m.mode != modeResources {
		t.Errorf("back from the Overview: mode=%v", m.mode)
	}
	m.handleKey(runes("q"))
	if m.mode != modeList || m.resources != nil {
		t.Errorf("q: mode=%v", m.mode)
	}
}

func TestParseMemoryLimit(t *testing.T) {
	for in, want := range map[string]uint64{"": 0, "512M": 512 << 20, "2g": 2 << 30, "1.5 G": 3 << 29, "100MB": 100 << 20, "64MiB": 64 << 20, "2048K": 2 << 20} {
		if n, err := parseMemoryLimit(in); err != nil || n != want {
			t.Errorf("%q: %d, %v; want %d", in, n, err, want)
		}
	}
	for _, in := range []string{"512", "0M", "10K", "lots", "-1G", "50%", "1GG"} {
		if n, err := parseMemoryLimit(in); err == nil {
			t.Errorf("%q passes, as %d", in, n)
		}
	}
}

func TestSetLimits(t *testing.T) {
	m := resourcesModel(t)
	svc := m.cfg.Services[0]
	ask := func(cpu bool, u systemd.Usage) {
		t.Helper()
		var cmd = m.setMemoryLimit(svc)
		if cpu {
			cmd = m.setCPULimit(svc)
		}
		msg := cmd().(askLimitMsg)
		msg.usage = u
		m.Update(msg)
		if m.prompt == nil {
			t.Fatal("it doesn't ask")
		}
	}
	for _, c := range []struct {
		cpu   bool
		u     systemd.Usage
		typed string
		runs  string // what the command sets ("" for none)
		msg   string
	}{
		{false, systemd.Usage{}, "512M", "MemoryMax=536870912", "set MemoryMax"},
		{false, systemd.Usage{MemoryMax: 200 << 20}, "", "MemoryMax=infinity", "set MemoryMax"},
		{false, systemd.Usage{MemoryMax: 200 << 20}, "200M", "", "stays as it is"},
		{false, systemd.Usage{}, "512", "", "isn't an amount of memory"},
		{true, systemd.Usage{}, "50", "CPUQuota=50%", "set CPUQuota"},
		{true, systemd.Usage{CPUQuota: 50}, "", "CPUQuota=", "set CPUQuota"},
		{true, systemd.Usage{}, "0", "", "isn't a CPU limit"},
	} {
		ask(c.cpu, c.u)
		if cur := m.prompt.ti.Value(); c.u.MemoryMax > 0 && cur != "200M" || c.u.CPUQuota > 0 && cur != "50" {
			t.Errorf("the prompt starts with %q", cur)
		}
		cmd := typeText(m, c.typed)
		if (cmd != nil) != (c.runs != "") || !strings.Contains(m.msg, c.msg) {
			t.Errorf("%q: runs %v, says %q", c.typed, cmd != nil, m.msg)
		}
	}
	// A limit below what it uses now needs a yes.
	ask(false, systemd.Usage{Memory: 300 << 20})
	if cmd := typeText(m, "200M"); cmd != nil || m.prompt == nil || !strings.Contains(m.prompt.label, "uses 300.0M now") {
		t.Fatalf("no question before a limit that kills it")
	}
	if cmd := typeText(m, "no"); cmd != nil {
		t.Error("no sets the limit")
	}
	ask(false, systemd.Usage{Memory: 300 << 20})
	typeText(m, "200M")
	if cmd := typeText(m, "yes"); cmd == nil {
		t.Error("yes doesn't set the limit")
	}
	if m.setMemoryLimit(m.cfg.Services[2]) != nil || !m.msgErr {
		t.Error("a system service gets a limit")
	}
}
