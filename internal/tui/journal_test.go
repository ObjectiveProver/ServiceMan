package tui

import (
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"serviceman/internal/config"
)

// typeText types s in the prompt, after clearing it, and presses RET.
func typeText(m *Model, s string) tea.Cmd {
	m.handleKey(tea.KeyMsg{Type: tea.KeyCtrlU})
	m.handleKey(runes(s))
	return m.handleKey(keyEnter)
}

func journalModel(t *testing.T, journalctl string) *Model {
	t.Helper()
	fakeBins(t, map[string]string{"journalctl": journalctl})
	m := screensModel(t)
	m.cfg.Services = append(m.cfg.Services, config.Service{Unit: "web-worker.service", Scope: config.User}, config.Service{Unit: "db.service", Scope: config.User})
	t.Cleanup(func() {
		if m.pager != nil {
			m.pager.stop()
		}
	})
	return m
}

// drain runs the stream's commands until it ends.
func drain(t *testing.T, m *Model, cmd tea.Cmd) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); cmd != nil; {
		if time.Now().After(end) {
			t.Fatal("the stream doesn't end")
		}
		cmd = m.update(cmd())
	}
}

func shownUnits(m *Model) string {
	var out []string
	for _, s := range m.pager.journal.q.Services {
		out = append(out, strings.TrimSuffix(s.Unit, ".service"))
	}
	return strings.Join(out, " ")
}

func TestJournalFilters(t *testing.T) {
	m := journalModel(t, `echo '{"MESSAGE":"it broke: error 5","_COMM":"web","__REALTIME_TIMESTAMP":"1798229141000000"}'; echo '{"MESSAGE":"hello","_COMM":"web","__REALTIME_TIMESTAMP":"1798229141000000"}'`)
	m.w = 140
	drain(t, m, m.handleKey(keyEnter))
	if view := ansi.Strip(m.View()); !strings.Contains(view, "Journal    web.service") || !strings.Contains(view, "web: hello") || !strings.Contains(view, "Level (l)   Time (t)   Boot (b)   Services (s)") {
		t.Errorf("RET:\n%s", view)
	}

	m.handleKey(runes("w"))
	drain(t, m, m.handleKey(runes("l")))
	drain(t, m, m.handleKey(runes("l")))
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "Wrap (w): off    Errors ") || !strings.Contains(view, "error 5") || strings.Contains(view, "hello") {
		t.Errorf("l l doesn't show only errors, with wrapping still off:\n%s", view)
	}
	drain(t, m, m.handleKey(runes("l")))
	if f := m.pager.journal.filters(); len(f) != 0 {
		t.Errorf("the third l leaves %v", f)
	}

	m.handleKey(runes("t"))
	drain(t, m, typeText(m, "3h..2h"))
	args := strings.Join(m.pager.cmd.Args, " ")
	if !strings.Contains(args, "--since=-3h --until=-2h") {
		t.Errorf("t: %s", args)
	}
	if view := ansi.Strip(m.View()); !strings.Contains(view, "    3h..2h") || strings.Contains(view, "Live") || strings.Contains(view, "Ended") || strings.Contains(view, "Follow") {
		t.Errorf("a finished range:\n%s", view)
	}
	drain(t, m, m.handleKey(runes("b")))
	drain(t, m, m.handleKey(runes("b")))
	if f := strings.Join(m.pager.journal.filters(), ", "); f != "3h..2h, Previous boot" {
		t.Errorf("b b: %s", f)
	}
	m.handleKey(runes("q"))
	if m.mode != modeList || m.pager != nil {
		t.Errorf("q: mode=%v", m.mode)
	}
}

func TestJournalServices(t *testing.T) {
	m := journalModel(t, "exit 0")
	m.handleKey(keyCX)
	drain(t, m, m.handleKey(runes("l")))
	if view := ansi.Strip(m.View()); shownUnits(m) != "web web-worker db" || !strings.Contains(view, "Journal    3 services") || !strings.Contains(view, "Nothing logged.") {
		t.Fatalf("C-x l: %s\n%s", shownUnits(m), view)
	}
	for _, c := range []struct{ typed, want string }{
		{"we d", "web web-worker db"}, {"web", "web"}, {"WORK", "web-worker"}, {"nope", "web-worker"}, {"", "web web-worker db"},
	} {
		m.handleKey(runes("s"))
		drain(t, m, typeText(m, c.typed))
		if got := shownUnits(m); got != c.want {
			t.Errorf("s %q: %s, want %s", c.typed, got, c.want)
		}
		if c.typed == "nope" && !m.msgErr {
			t.Error("no word on a name that matches nothing")
		}
	}
	// An untracked unit, as opened from Problems, can be shown again.
	m.startLogStream(config.Service{Unit: "cron.service", Scope: config.User})
	m.pager.back = modeProblems
	m.handleKey(runes("s"))
	m.handleKey(runes(" db"))
	drain(t, m, m.handleKey(keyEnter))
	if got := shownUnits(m); got != "db cron" || m.pager.back != modeProblems {
		t.Errorf("cron and db: %s, back to %v", got, m.pager.back)
	}
}

// A system journal that can't be read isn't an empty one.
func TestJournalHidden(t *testing.T) {
	m := journalModel(t, "exit 0")
	m.cfg.Services = append(m.cfg.Services, config.Service{Unit: "ssh.service", Scope: config.System})
	if fs, _ := os.ReadDir("/var/log/journal"); len(fs) == 0 || os.Geteuid() == 0 {
		t.Skip("needs a system journal that this user can't read")
	}
	drain(t, m, m.openAllJournals())
	if !strings.Contains(m.msg, "system services' lines are missing") {
		t.Skipf("this user can read the system journal")
	}
	drain(t, m, m.startLogStream(m.cfg.Services[3]))
	if view := ansi.Strip(m.View()); !strings.Contains(view, "Only members of the systemd-journal group") {
		t.Errorf("no reason for the empty journal:\n%s", view)
	}
}
