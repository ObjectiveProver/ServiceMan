package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// candidate is one M-x entry: the command's name ("Set env file") and its
// keys in Emacs notation ("C-k, d").
type candidate struct{ name, keys, desc string }

// cell is the command column's text: the label, then its keys.
func (c candidate) cell(here bool) string {
	label := c.name
	if here {
		label = sHighlight.Render(label)
	}
	if c.keys == "" {
		return label
	}
	return label + " " + sDim.Render("(") + sKey.Render(c.keys) + sDim.Render(")")
}

// refilter lists the commands that match what's typed, in their name, keys or
// description. The ones whose name fits best come first, since RET runs the
// first one: "unmask" is in the description of Mask too.
func (p *prompt) refilter() {
	p.matches = p.matches[:0]
	q := p.ti.Value()
	for i, c := range p.candidates {
		if matchAll(q, c.name+" "+c.keys+" "+c.desc) {
			p.matches = append(p.matches, i)
		}
	}
	if strings.TrimSpace(q) != "" {
		slices.SortStableFunc(p.matches, func(a, b int) int {
			return cmp.Compare(nameFit(q, p.candidates[a].name), nameFit(q, p.candidates[b].name))
		})
	}
	p.sel = 0
}

// nameFit is how well a name fits what's typed: 0 for the name itself, 1 for
// its beginning, 2 when all the words are in it, and 3 otherwise.
func nameFit(q, name string) int {
	q, name = strings.ToLower(strings.TrimSpace(q)), strings.ToLower(name)
	switch {
	case name == q:
		return 0
	case strings.HasPrefix(name, q):
		return 1
	case matchAll(q, name):
		return 2
	}
	return 3
}

func (p *prompt) candidatesView(w, maxH int) string {
	if len(p.candidates) == 0 {
		return ""
	}
	maxH = max(3, maxH)
	start := 0
	if p.sel >= maxH {
		start = p.sel - maxH + 1
	}
	var lines []string
	for i := start; i < len(p.matches) && len(lines) < maxH; i++ {
		c := p.candidates[p.matches[i]]
		// The command column never shrinks; long descriptions get cut off.
		desc := sDesc.Render(c.desc)
		if i == p.sel {
			desc = sDescSel.Render(c.desc)
		}
		line := cursorMark(i == p.sel) + pad(c.cell(i == p.sel), p.nameW) + colGap + " " + desc
		lines = append(lines, trunc(line, w))
	}
	if len(lines) == 0 {
		lines = append(lines, gutter+sDim.Render("[No match]"))
	}
	return strings.Join(lines, "\n")
}

// paletteOpen reports whether the M-x command list is showing (only the
// palette prompt has candidates); it then takes the whole screen.
func (m *Model) paletteOpen() bool {
	return m.prompt != nil && len(m.prompt.candidates) > 0
}

// paletteView is the full-height M-x screen above the footer: the usual top
// bar, then the matching commands with their keys.
func (m *Model) paletteView(w, h int) string {
	p := m.prompt
	count := sDim.Render(fmt.Sprintf("%d/%d commands", len(p.matches), len(p.candidates)))
	cancel := sDim.Render("Cancel (") + sKey.Render("C-g/ESC ESC") + sDim.Render(")")
	return topBar(w, "Commands", []string{count}, cancel) + "\n" + p.candidatesView(w, h-2)
}

// openPalette is M-x: run any command by (fuzzy) name.
func (m *Model) openPalette() tea.Cmd {
	p := newPrompt("M-x ", "")
	for _, c := range commands {
		if c.name == "Run command" {
			continue
		}
		cd := candidate{name: c.name, keys: strings.Join(c.allKeyNames(), ", "), desc: c.desc}
		p.candidates = append(p.candidates, cd)
		p.nameW = max(p.nameW, ansi.StringWidth(cd.cell(false)))
	}
	p.refilter()
	p.onSubmit = func(m *Model, name string) tea.Cmd {
		return runCommand(m, *commandNamed(name))
	}
	m.prompt = p
	return nil
}
