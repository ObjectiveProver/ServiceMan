package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"serviceman/internal/config"
	"serviceman/internal/systemd"
)

func TestUnitFiles(t *testing.T) {
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)
	const out = "# /etc/x/web.service\n# A comment\n[Unit]\nDescription=error pages\n\n# /etc/x/web.service.d/a.conf\n[Service]\n# /not a file\n"
	fakeBins(t, map[string]string{"systemctl": `case "$*" in "--user cat --no-pager -- web.service") printf '` + strings.ReplaceAll(out, "\n", `\n`) + `';; *) echo "No files found" >&2; exit 1;; esac`})
	m := screensModel(t)
	m.handleKey(keyCX)
	m.Update(m.handleKey(runes("u"))())
	if got := strings.Join(m.pager.lines, "\n"); ansi.Strip(got) != strings.TrimSuffix(strings.ReplaceAll(out, "# /etc", "/etc"), "\n") {
		t.Errorf("the files:\n%s", ansi.Strip(got))
	}
	for i, want := range []string{sKey.Render("/etc/x/web.service"), sDim.Render("# A comment"), sBold.Render("[Unit]"), "Description=error pages", "",
		sKey.Render("/etc/x/web.service.d/a.conf"), sBold.Render("[Service]"), sDim.Render("# /not a file")} {
		if m.pager.lines[i] != want {
			t.Errorf("line %d: %q, want %q", i, m.pager.lines[i], want)
		}
	}
	if got := m.pager.style("Restart=on-failure"); got != "Restart=on-failure" {
		t.Errorf("colored like an error: %q", got)
	}
	if m.showStatus(config.Service{Unit: "web.service", Scope: config.User}); m.pager.style("failure") != sRed.Render("failure") {
		t.Error("an error in the status isn't red")
	}
	m.Update(m.showUnitFiles(config.Service{Unit: "gone.service", Scope: config.System})())
	if view := ansi.Strip(m.View()); !strings.Contains(view, "Unit files    gone.service") || !strings.Contains(view, "No files found") {
		t.Errorf("no files:\n%s", view)
	}
}

func TestSecurityLines(t *testing.T) {
	sec := systemd.Security{Exposure: 9.4, Rating: "UNSAFE", Checks: []systemd.SecurityCheck{
		{Name: "User=", Description: "Runs as root", Exposure: 0.4}, {Name: "Delegate=", Description: "No", Good: true}}}
	got := ansi.Strip(strings.Join(securityLines(config.Service{Unit: "web.service", Scope: config.User}, sec), "\n"))
	for _, want := range []string{"web.service: exposure 9.4 of 10 (unsafe)", "it counts what only root can do", "\nWHAT ADDS TO IT, THE MOST FIRST\n0.4  User=      Runs as root\n", "\nALREADY RESTRICTED\n✓    Delegate=  No"} {
		if !strings.Contains(got, want) {
			t.Errorf("the page lacks %q:\n%s", want, got)
		}
	}
	if got := ansi.Strip(strings.Join(securityLines(config.Service{Unit: "a.service", Scope: config.System}, sec), "\n")); strings.Contains(got, "user service") {
		t.Errorf("a system service:\n%s", got)
	}
}
