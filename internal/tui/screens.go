package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// C-x and a letter opens what takes the whole screen, while M-x runs any
// command by name. C-x alone shows the menu of its letters.

// screenKey is a letter after C-x and the name of the command it runs.
type screenKey struct{ key, command string }

// screenGroup is a part of the menu. The title of a service group follows
// the selected service's name; without a service the group isn't shown.
type screenGroup struct {
	title   string
	service bool
	keys    []screenKey
}

// screenGroups is the C-x menu. Small letters are ServiceMan's own screens,
// capital letters open a file in Emacs.
var screenGroups = []screenGroup{
	{"", true, []screenKey{{"o", "Overview"}, {"i", "Status"}, {"u", "Unit files"}, {"s", "Security"}, {"e", "Edit service"}}},
	{": files in Emacs", true, []screenKey{{"L", "View log file"}, {"U", "Edit unit file"}, {"O", "Edit override"},
		{"C", "Edit app config"}, {"E", "Edit env file"}}},
	{"ServiceMan", false, []screenKey{{"l", "Follow all journals"}, {"p", "Problems"}, {"t", "Timers"}, {"h", "History"}, {"r", "Resources"}, {"c", "New service"}, {"a", "Track services"}, {"?", "Help"}, {"ctrl+c", "Quit"}}},
}

// commandNamed is the command called name, or nil.
func commandNamed(name string) *command {
	for i := range commands {
		if commands[i].name == name {
			return &commands[i]
		}
	}
	return nil
}

// screenCommand is the command a key runs after C-x, or nil.
func screenCommand(key string) *command {
	for _, g := range screenGroups {
		for _, k := range g.keys {
			if k.key == key {
				return commandNamed(k.command)
			}
		}
	}
	return nil
}

// keyNames is the command's own keys in Emacs notation.
func (c command) keyNames() []string {
	var ks []string
	for _, k := range strings.Fields(c.keys) {
		ks = append(ks, emacsKey(k))
	}
	return ks
}

// allKeyNames is keyNames and the command's C-x key, if it has one.
func (c command) allKeyNames() []string {
	ks := c.keyNames()
	for _, g := range screenGroups {
		for _, k := range g.keys {
			if k.command == c.name {
				ks = append(ks, emacsKey("ctrl+x "+k.key))
			}
		}
	}
	return ks
}

// screensAvailable reports whether C-x opens screens here: in the services
// list and the viewers opened from it. A form would lose what was typed, and
// the other screens don't show which service is selected in the list.
func (m *Model) screensAvailable() bool {
	return m.prompt == nil && (m.mode == modeList || (m.mode == modePager && m.pager.back == modeList))
}

// screensOpen reports whether the C-x menu is showing.
func (m *Model) screensOpen() bool {
	return m.screensAvailable() && strings.HasPrefix(m.prefix, "ctrl+x")
}

// openScreen runs a command of the C-x menu. A viewer it was opened from
// stays unless another screen took its place, so it's still there after
// Emacs or an error.
func (m *Model) openScreen(c command) tea.Cmd {
	old := m.pager
	cmd := runCommand(m, c)
	if old != nil && (m.pager != old || m.mode != modePager) {
		old.stop()
		if m.pager == old {
			m.pager = nil
		}
	}
	return cmd
}

// screensView is the full-height C-x menu above the footer.
func (m *Model) screensView(w, h int) string {
	type row struct {
		key  string
		cand candidate
	}
	keyW, nameW := 0, 0
	rows := make([][]row, len(screenGroups))
	for i, g := range screenGroups {
		for _, k := range g.keys {
			c := commandNamed(k.command)
			r := row{emacsKey(k.key), candidate{name: c.name, keys: strings.Join(c.keyNames(), ", "), desc: c.desc}}
			rows[i] = append(rows[i], r)
			keyW = max(keyW, ansi.StringWidth(r.key))
			nameW = max(nameW, ansi.StringWidth(r.cand.cell(false)))
		}
	}

	svc := m.selected()
	var groups, short []string
	for i, g := range screenGroups {
		title := g.title
		if g.service {
			if svc == nil {
				continue
			}
			title = svc.Unit + g.title
		}
		lines := []string{gutter + sBold.Render(trunc(title, max(1, w-len(gutter))))}
		for _, r := range rows[i] {
			lines = append(lines, trunc(gutter+sKey.Render(pad(r.key, keyW))+colGap+pad(r.cand.cell(false), nameW)+colGap+" "+sDesc.Render(r.cand.desc), w))
		}
		groups = append(groups, strings.Join(lines, "\n"))

		// The same keys side by side, without descriptions.
		cellW := keyW + len(colGap) + nameW
		cols := max(1, (w-len(gutter)+len(colGap))/(cellW+len(colGap)))
		short = append(short, lines[0])
		for len(rows[i]) > 0 {
			line := gutter
			for _, r := range rows[i][:min(cols, len(rows[i]))] {
				line += sKey.Render(pad(r.key, keyW)) + colGap + pad(r.cand.cell(false), nameW) + colGap
			}
			short = append(short, trunc(line, w))
			rows[i] = rows[i][min(cols, len(rows[i])):]
		}
	}
	// Every key matters more than the space between groups, and than what
	// the keys do.
	body := strings.Join(groups, "\n\n")
	if strings.Count(body, "\n")+1 > h-2 {
		body = strings.Join(groups, "\n")
	}
	if strings.Count(body, "\n")+1 > h-2 {
		body = strings.Join(short, "\n")
	}
	cancel := sDim.Render("Cancel (") + sKey.Render("C-g/ESC ESC") + sDim.Render(")")
	return topBar(w, "Screens", nil, cancel) + "\n" + body
}
