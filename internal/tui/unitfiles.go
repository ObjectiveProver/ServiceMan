package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"serviceman/internal/config"
	"serviceman/internal/systemd"
)

// showUnitFiles is C-x u: a unit's file and its overrides, to read.
func (m *Model) showUnitFiles(s config.Service) tea.Cmd {
	return m.showLines("Unit files", s.Unit, func() []string {
		out, err := systemd.UnitFiles(s.Scope, s.Unit)
		if err != nil {
			return []string{sRed.Render(err.Error())}
		}
		return unitFileLines(out)
	})
}

// unitFileLines colors the output of systemctl cat: the names of the files,
// the sections and the comments.
func unitFileLines(out string) []string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	file := true // the next comment names a file: the first line, and after a blank one
	for i, l := range lines {
		switch {
		case file && strings.HasPrefix(l, "# /"):
			lines[i] = sKey.Render(config.Tilde(strings.TrimPrefix(l, "# ")))
		case strings.HasPrefix(l, "#"), strings.HasPrefix(l, ";"):
			lines[i] = sDim.Render(l)
		case strings.HasPrefix(l, "["):
			lines[i] = sBold.Render(l)
		}
		file = l == ""
	}
	return lines
}

// showSecurity is C-x s: what a unit's settings let its program do to the
// computer.
func (m *Model) showSecurity(s config.Service) tea.Cmd {
	return m.showLines("Security", s.Unit, func() []string {
		sec, err := systemd.ShowSecurity(s.Scope, s.Unit)
		if err != nil {
			return []string{sRed.Render(err.Error())}
		}
		return securityLines(s, sec)
	})
}

func securityLines(s config.Service, sec systemd.Security) []string {
	style := sGreen
	switch {
	case sec.Exposure >= 7:
		style = sRed
	case sec.Exposure >= 4:
		style = sYellow
	}
	out := []string{
		sBold.Render(s.Unit) + ": exposure " + style.Render(fmt.Sprintf("%.1f of 10", sec.Exposure)) + sDim.Render(" ("+strings.ToLower(sec.Rating)+")"),
		"",
		sDim.Render("How much harm its program could do if it were broken into, by the settings in the unit file (systemd's"),
		sDim.Render("own rating). It doesn't look at the program itself."),
	}
	if s.Scope == config.User {
		out = append(out, "",
			sDim.Render("The rating is too strict with user services: it counts what only root can do, such as loading kernel"),
			sDim.Render("modules, although they don't run as root. Not every setting works for them either: some need"),
			sDim.Render("PrivateUsers=yes too, and with CapabilityBoundingSet= they don't start. Try them one at a time."))
	}
	nameW := 0
	for _, c := range sec.Checks {
		nameW = max(nameW, len(c.Name))
	}
	nameW = min(nameW, 44)
	list := func(title string, good bool) {
		n := 0
		for _, c := range sec.Checks {
			if c.Good != good {
				continue
			}
			if n++; n == 1 {
				out = append(out, "", sHeader.Render(title))
			}
			pts := sDim.Render("✓  ")
			if !good {
				pts = fmt.Sprintf("%.1f", c.Exposure)
			}
			out = append(out, pts+colGap+pad(c.Name, nameW)+colGap+sDim.Render(c.Description))
		}
	}
	list("WHAT ADDS TO IT, THE MOST FIRST", false)
	list("ALREADY RESTRICTED", true)
	return out
}
