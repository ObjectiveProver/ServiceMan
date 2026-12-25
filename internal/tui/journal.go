package tui

import (
	"fmt"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"serviceman/internal/config"
	"serviceman/internal/systemd"
)

// journal is what a journal viewer shows. Its filters each have a key there.
type journal struct {
	q     systemd.LogQuery
	words string // typed for Services ("" for all the tracked ones)
	time  string // typed for Since and Until
}

// startLogStream opens a service's journal, live, in the pager.
func (m *Model) startLogStream(s config.Service) tea.Cmd {
	return m.openJournal(journal{q: systemd.LogQuery{Services: []config.Service{s}}, words: s.Unit})
}

// openAllJournals is C-x l: the journals of all tracked services together.
func (m *Model) openAllJournals() tea.Cmd {
	if len(m.cfg.Services) == 0 {
		m.setErr("No tracked services")
		return nil
	}
	cmd := m.openJournal(journal{q: systemd.LogQuery{Services: slices.Clone(m.cfg.Services)}})
	if m.pager.note != "" && len(m.cfg.Services) > 1 {
		m.setAnswer(answerMsg{lines: []string{"The system services' lines are missing: only members of the systemd-journal group can read them."}})
	}
	return cmd
}

func (m *Model) openJournal(j journal) tea.Cmd {
	subject := j.q.Services[0].Unit
	if n := len(j.q.Services); n > 1 {
		subject = plural(n, "service")
	}
	p := newPager("Journal", subject)
	p.journal = &j
	m.pager, m.mode = p, modePager
	if slices.ContainsFunc(j.q.Services, func(s config.Service) bool { return s.Scope == config.System }) && systemd.JournalHidden(config.System) {
		p.note = "Only members of the systemd-journal group can read what system services log."
	}
	return p.stream(j.q.Cmd(), systemd.NewLogFormatter(j.q).Lines)
}

// refilter shows the journal again with other filters, in place.
func (j journal) refilter(m *Model, old *pager) tea.Cmd {
	old.stop()
	cmd := m.openJournal(j)
	m.pager.wrap, m.pager.search, m.pager.back = old.wrap, old.search, old.back
	return cmd
}

// key handles the filters' keys. ok is false for the other ones.
func (j journal) key(m *Model, p *pager, k string) (cmd tea.Cmd, ok bool) {
	switch k {
	case "l":
		j.q.Level = map[systemd.Level]systemd.Level{systemd.LevelAny: systemd.LevelWarning, systemd.LevelWarning: systemd.LevelError}[j.q.Level]
	case "b":
		j.q.Boot = map[string]string{"": "0", "0": "-1"}[j.q.Boot]
	case "t":
		pr := newPrompt("Since, or from..to (1h, 14:30, yesterday, 2026-12-24 03:00; empty = any time): ", j.time)
		pr.onSubmit = func(m *Model, v string) tea.Cmd {
			j.time = strings.TrimSpace(v)
			j.q.Since, j.q.Until = systemd.ParseTimeRange(j.time)
			return j.refilter(m, p)
		}
		m.prompt = pr
		return nil, true
	case "s":
		pr := newPrompt("Services (parts of names; empty = all tracked): ", j.words)
		pr.onSubmit = func(m *Model, v string) tea.Cmd {
			svcs := servicesNamed(v, m.cfg.Services, j.q.Services)
			if len(svcs) == 0 {
				m.setErr("No tracked service matches %q", v)
				return nil
			}
			j.words, j.q.Services = strings.TrimSpace(v), svcs
			return j.refilter(m, p)
		}
		m.prompt = pr
		return nil, true
	default:
		return nil, false
	}
	return j.refilter(m, p), true
}

// servicesNamed are the tracked services, and the ones shown already, that
// any of the words is a part of. A word that is a whole name means only that
// service. Without words it's all the tracked ones.
func servicesNamed(words string, tracked, shown []config.Service) []config.Service {
	ws := strings.Fields(strings.ToLower(words))
	if len(ws) == 0 {
		return slices.Clone(tracked)
	}
	all := slices.Clone(tracked)
	for _, s := range shown {
		if !slices.ContainsFunc(all, func(o config.Service) bool { return o.Key() == s.Key() }) {
			all = append(all, s)
		}
	}
	want := map[string]bool{}
	for _, w := range ws {
		exact := false
		for _, s := range all {
			if u := strings.ToLower(s.Unit); u == w || u == w+".service" {
				want[s.Key()], exact = true, true
			}
		}
		for _, s := range all {
			if !exact && strings.Contains(strings.ToLower(s.Unit), w) {
				want[s.Key()] = true
			}
		}
	}
	return slices.DeleteFunc(all, func(s config.Service) bool { return !want[s.Key()] })
}

// filters are the ones that are on, for the top bar.
func (j journal) filters() []string {
	var out []string
	switch j.q.Level {
	case systemd.LevelWarning:
		out = append(out, "Warnings and errors")
	case systemd.LevelError:
		out = append(out, "Errors")
	}
	switch {
	case j.q.Until != "":
		out = append(out, j.time)
	case j.q.Since != "":
		out = append(out, "Since "+j.time)
	}
	switch j.q.Boot {
	case "0":
		out = append(out, "This boot")
	case "-1":
		out = append(out, "Previous boot")
	}
	return out
}

// empty is what an empty journal says.
func (j journal) empty(p *pager) string {
	what := "Nothing logged"
	if len(j.filters()) > 0 {
		what = fmt.Sprintf("Nothing logged matches (%s)", strings.Join(j.filters(), ", "))
	}
	if p.live {
		return what + " so far; new lines show up here."
	}
	return what + "."
}
