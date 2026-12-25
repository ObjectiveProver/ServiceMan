package tui

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"serviceman/internal/config"
	"serviceman/internal/systemd"
)

var (
	memoryLimit = regexp.MustCompile(`^(\d+(?:\.\d+)?)([KMGT])$`)
	cpuLimit    = regexp.MustCompile(`^(\d+)%?$`)
)

// parseMemoryLimit reads a limit such as "512M" (0 for none).
func parseMemoryLimit(v string) (n uint64, err error) {
	v = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(v), " ", ""))
	if v == "" {
		return 0, nil
	}
	m := memoryLimit.FindStringSubmatch(strings.TrimSuffix(strings.TrimSuffix(v, "B"), "I"))
	if m == nil {
		return 0, fmt.Errorf("%q isn't an amount of memory: use a number and K, M, G or T, such as 512M", v)
	}
	f, _ := strconv.ParseFloat(m[1], 64)
	n = uint64(f * float64(uint64(1)<<(10*(strings.Index("KMGT", m[2])+1))))
	if n < 1<<20 {
		return 0, fmt.Errorf("%s is too little for any program", v)
	}
	return n, nil
}

// setMemoryLimit is M-x "Set memory limit", and m in Resources.
func (m *Model) setMemoryLimit(svc config.Service) tea.Cmd {
	if m.systemRefused(svc) {
		return nil
	}
	return m.askLimit(svc, func(m *Model, u systemd.Usage) {
		cur := ""
		if u.MemoryMax > 0 {
			cur = strings.Replace(humanBytes(u.MemoryMax), ".0", "", 1)
		}
		p := newPrompt("Memory limit for "+svc.Unit+" (512M, 2G; empty = none): ", cur)
		p.onSubmit = func(m *Model, v string) tea.Cmd {
			if strings.TrimSpace(v) == cur { // cur is rounded, so it could change the limit a little
				m.setMsg("The memory limit of %s stays as it is", svc.Unit)
				return nil
			}
			n, err := parseMemoryLimit(v)
			if err != nil {
				m.setErr("%v", err)
				return nil
			}
			if n == 0 {
				return m.applyLimit(svc, "MemoryMax", "infinity", "no memory limit")
			}
			apply := func(m *Model) tea.Cmd {
				return m.applyLimit(svc, "MemoryMax", strconv.FormatUint(n, 10), "a memory limit of "+humanBytes(n))
			}
			if n < u.Memory {
				m.yesOrNo(fmt.Sprintf("%s uses %s now, so the system may kill it. Limit it to %s?", svc.Unit, humanBytes(u.Memory), humanBytes(n)), apply)
				return nil
			}
			return apply(m)
		}
		m.prompt = p
	})
}

// setCPULimit is M-x "Set CPU limit", and c in Resources.
func (m *Model) setCPULimit(svc config.Service) tea.Cmd {
	if m.systemRefused(svc) {
		return nil
	}
	return m.askLimit(svc, func(m *Model, u systemd.Usage) {
		cur := ""
		if u.CPUQuota > 0 {
			cur = fmt.Sprint(u.CPUQuota)
		}
		p := newPrompt("CPU limit for "+svc.Unit+", in percent of one CPU (50, 200; empty = none): ", cur)
		p.onSubmit = func(m *Model, v string) tea.Cmd {
			v = strings.TrimSpace(v)
			if v == "" {
				return m.applyLimit(svc, "CPUQuota", "", "no CPU limit")
			}
			g := cpuLimit.FindStringSubmatch(v)
			if g == nil || strings.Trim(g[1], "0") == "" {
				m.setErr("%q isn't a CPU limit: use a percentage of one CPU above 0, such as 50", v)
				return nil
			}
			return m.applyLimit(svc, "CPUQuota", g[1]+"%", "a CPU limit of "+g[1]+"%")
		}
		m.prompt = p
	})
}

// askLimitMsg opens a limit's prompt once its present value is known.
type askLimitMsg struct {
	usage systemd.Usage
	err   error
	ask   func(m *Model, u systemd.Usage)
}

func (m *Model) askLimit(svc config.Service, ask func(*Model, systemd.Usage)) tea.Cmd {
	return func() tea.Msg {
		u, err := systemd.ShowUsage(svc.Scope, []string{svc.Unit})
		return askLimitMsg{u[svc.Unit], err, ask}
	}
}

func (m *Model) applyLimit(svc config.Service, property, value, what string) tea.Cmd {
	return m.runSystemctlThen(systemd.SetPropertyCmd(svc.Unit, property, value), nil, "set "+property+" of "+svc.Unit, func(m *Model) tea.Cmd {
		m.setMsg("%s has %s, from now on", svc.Unit, what)
		return m.refreshCmd()
	})
}
