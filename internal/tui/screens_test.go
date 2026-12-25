package tui

import (
	"os/exec"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"serviceman/internal/config"
	"serviceman/internal/systemd"
)

var (
	keyCX  = tea.KeyMsg{Type: tea.KeyCtrlX}
	keyEsc = tea.KeyMsg{Type: tea.KeyEsc}
)

func screensModel(t *testing.T) *Model {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	return &Model{cfg: &config.Config{Services: []config.Service{{Unit: "web.service", Scope: config.User}}},
		status: map[string]systemd.Status{}, w: 110, h: 30}
}

// Every C-x key runs a command that exists, and no key is used twice.
func TestScreenKeys(t *testing.T) {
	seen := map[string]bool{}
	for _, g := range screenGroups {
		for _, k := range g.keys {
			c := commandNamed(k.command)
			if c == nil {
				t.Errorf("C-x %s: no command %q", k.key, k.command)
				continue
			}
			if c.needSvc != g.service {
				t.Errorf("C-x %s: %q is in the wrong group", k.key, k.command)
			}
			if seen[k.key] {
				t.Errorf("C-x %s is there twice", k.key)
			}
			seen[k.key] = true
		}
	}
}

// C-x shows the menu, with every letter, until the next key.
func TestScreensMenu(t *testing.T) {
	m := screensModel(t)
	m.handleKey(keyCX)
	view := ansi.Strip(m.View())
	lines := strings.Split(view, "\n")
	if len(lines) != m.h || !strings.Contains(lines[0], "Screens") || strings.TrimSpace(lines[len(lines)-1]) != "C-x-" {
		t.Fatalf("not the menu:\n%s", view)
	}
	for _, want := range []string{"  web.service\n", "  i    Status (i)", "  l    Follow all journals", "  web.service: files in Emacs\n", "  U    Edit unit file ", "  a    Track services (t)", "  C-c  Quit (q)"} {
		if !strings.Contains(view, want) {
			t.Errorf("the menu lacks %q:\n%s", want, view)
		}
	}
	// A short terminal still shows every key.
	m.w, m.h = 80, 18
	view = ansi.Strip(m.View())
	for _, g := range screenGroups {
		for _, k := range g.keys {
			if !strings.Contains(view, emacsKey(k.key)+" ") || !strings.Contains(view, k.command) {
				t.Errorf("C-x %s (%s) is cut off in %d lines:\n%s", k.key, k.command, m.h, view)
			}
		}
	}
	m.w, m.h = 110, 30
	// Without services, only what doesn't need one.
	m.cfg.Services = nil
	if view := ansi.Strip(m.View()); strings.Contains(view, "Status (i)") || !strings.Contains(view, "New service (c)") {
		t.Errorf("the menu without services:\n%s", view)
	}
	m.handleKey(keyCG)
	for k, want := range map[string]string{"i": "No service selected", "l": "No tracked services"} {
		m.handleKey(keyCX)
		m.handleKey(runes(k))
		if m.msg != want || m.mode != modeList {
			t.Errorf("C-x %s without services: %q", k, m.msg)
		}
	}
}

// C-g and ESC ESC (slow, or fast and arriving as M-ESC) close the menu; an
// unknown letter says so.
func TestScreensMenuCancel(t *testing.T) {
	for name, keys := range map[string][]tea.KeyMsg{
		"C-g":          {keyCG},
		"ESC ESC":      {keyEsc, keyEsc},
		"M-ESC":        {{Type: tea.KeyEsc, Alt: true}},
		"ESC then C-g": {keyEsc, keyCG},
	} {
		m := screensModel(t)
		m.handleKey(keyCX)
		for _, k := range keys {
			if !m.screensOpen() {
				t.Errorf("%s: closed too early", name)
			}
			m.handleKey(k)
		}
		if m.screensOpen() || m.prefix != "" || m.msg != "Quit" {
			t.Errorf("%s: prefix=%q msg=%q", name, m.prefix, m.msg)
		}
	}
	m := screensModel(t)
	m.handleKey(keyCX)
	m.handleKey(runes("z"))
	if m.screensOpen() || m.msg != "C-x z is undefined" {
		t.Errorf("C-x z: %q", m.msg)
	}
}

// From a viewer, a screen takes its place and stops its stream; an error
// leaves it open.
func TestScreensFromViewer(t *testing.T) {
	m := screensModel(t)
	p := newPager("Journal", "web.service")
	p.stream(exec.Command("sleep", "60"), nil)
	m.pager, m.mode = p, modePager

	m.handleKey(keyCX)
	m.handleKey(runes("L")) // there's no log file
	if m.pager != p || m.mode != modePager || !m.msgErr {
		t.Fatalf("after an error: mode=%v msg=%q", m.mode, m.msg)
	}
	select {
	case <-p.done:
		t.Fatal("the stream was stopped by an error")
	default:
	}

	m.handleKey(keyCX)
	m.handleKey(runes("?"))
	if m.pager == p || m.pager == nil || m.pager.title != "Keybindings" || m.msg != "" {
		t.Fatalf("C-x ? didn't open the help (msg %q)", m.msg)
	}
	select {
	case <-p.done:
	default:
		t.Error("the journal's stream still runs")
	}

	m.handleKey(keyCX)
	m.handleKey(runes("a"))
	if m.mode != modePicker || m.pager != nil {
		t.Errorf("C-x a from the help: mode=%v pager=%v", m.mode, m.pager)
	}
}

// In a form, C-x opens nothing, so what was typed isn't lost.
func TestScreensNotInForm(t *testing.T) {
	m := screensModel(t)
	m.openForm(nil)
	f := m.form
	m.handleKey(keyCX)
	if m.screensOpen() {
		t.Error("the menu opened over a form")
	}
	m.handleKey(runes("l"))
	if m.form != f || m.mode != modeForm || !strings.HasPrefix(m.msg, "C-x l is undefined here") {
		t.Errorf("mode=%v msg=%q", m.mode, m.msg)
	}
}
