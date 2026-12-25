package tui

import (
	"fmt"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"serviceman/internal/config"
	"serviceman/internal/health"
)

type healthTickMsg struct{}

type healthMsg map[string]health.Result

func healthTick() tea.Cmd {
	return tea.Tick(10*time.Second, func(time.Time) tea.Msg { return healthTickMsg{} })
}

func (m *Model) healthCmd() tea.Cmd {
	var svcs []config.Service
	for _, s := range m.cfg.Services {
		if s.URL != "" {
			svcs = append(svcs, s)
		}
	}
	if len(svcs) == 0 {
		return nil
	}
	// m.status is replaced on every refresh, never changed in place, so the
	// goroutine can read it.
	status, cache := m.status, m.infoCache
	return func() tea.Msg {
		return healthMsg(health.CheckAll(svcs, func(s config.Service) string { return status[s.Key()].ExecPath }, cache))
	}
}

func (m *Model) healthCell(s config.Service) string {
	if s.URL == "" {
		return sDim.Render("-")
	}
	r, ok := m.health[s.Key()]
	if !ok {
		return sDim.Render("…")
	}
	if r.Note != "" {
		return sDim.Render(r.Note)
	}
	if r.Err != nil {
		return sRed.Render("✖ down")
	}
	txt := fmt.Sprintf("%d %dms", r.Code, r.Dur.Milliseconds())
	switch {
	case r.Code < 400:
		return sGreen.Render(txt)
	case r.Code < 500:
		return sYellow.Render(txt)
	default:
		return sRed.Render(txt)
	}
}
