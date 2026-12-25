package tui

import (
	"cmp"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"serviceman/internal/config"
	"serviceman/internal/systemd"
)

// resources is the Resources screen (C-x r): what the tracked services use of
// the computer, and their limits. Each status refresh brings new numbers.
type resources struct {
	usage         map[string]systemd.Usage
	cpu           map[string]float64 // percent of one CPU since the look before; from the second look on
	at            time.Time          // of the last look (zero for none yet)
	err           error
	computer      string
	sort          int    // an index into resourceSorts
	sel           string // the selected service's key
	offset, listH int
	reading       bool
}

var resourceSorts = []string{"memory", "CPU", "the list's order"}

type resourcesMsg struct {
	p        *resources
	usage    map[string]systemd.Usage
	at       time.Time
	err      error
	computer string
}

func (m *Model) openResources() tea.Cmd {
	m.resources, m.mode = &resources{}, modeResources
	if s := m.selected(); s != nil {
		m.resources.sel = s.Key()
	}
	return m.resources.read(m)
}

func (p *resources) read(m *Model) tea.Cmd {
	if p.reading {
		return nil
	}
	p.reading = true
	svcs := slices.Clone(m.cfg.Services)
	return func() tea.Msg {
		usage, err := systemd.ShowServicesUsage(svcs)
		return resourcesMsg{p, usage, time.Now(), err, computerUse()}
	}
}

func (p *resources) set(msg resourcesMsg) {
	cpu := map[string]float64{}
	if dt := msg.at.Sub(p.at); !p.at.IsZero() && dt > 0 {
		for k, u := range msg.usage {
			// A restart begins again at 0.
			if old, ok := p.usage[k]; ok && u.CPU >= old.CPU && u.CPU > 0 {
				cpu[k] = 100 * float64(u.CPU-old.CPU) / float64(dt)
			}
		}
	}
	p.usage, p.cpu, p.at, p.err, p.computer, p.reading = msg.usage, cpu, msg.at, msg.err, msg.computer, false
}

// computerUse is how busy the whole computer is.
func computerUse() string {
	var parts []string
	b, _ := os.ReadFile("/proc/meminfo")
	kb := map[string]uint64{}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) >= 2 {
			kb[f[0]], _ = strconv.ParseUint(f[1], 10, 64)
		}
	}
	if total := kb["MemTotal:"]; total > 0 {
		parts = append(parts, fmt.Sprintf("%s of %s memory used", humanBytes((total-min(total, kb["MemAvailable:"]))<<10), humanBytes(total<<10)))
	}
	b, _ = os.ReadFile("/proc/loadavg")
	if f := strings.Fields(string(b)); len(f) > 0 {
		parts = append(parts, fmt.Sprintf("load %s on %s", f[0], plural(runtime.NumCPU(), "CPU")))
	}
	return strings.Join(parts, ", ")
}

// rows are the tracked services in the chosen order.
func (p *resources) rows(m *Model) []config.Service {
	rows := slices.Clone(m.cfg.Services)
	slices.SortStableFunc(rows, func(a, b config.Service) int {
		switch p.sort {
		case 0:
			return cmp.Compare(p.usage[b.Key()].Memory, p.usage[a.Key()].Memory)
		case 1:
			return cmp.Or(cmp.Compare(p.cpu[b.Key()], p.cpu[a.Key()]), cmp.Compare(p.usage[b.Key()].CPU, p.usage[a.Key()].CPU))
		}
		return 0
	})
	return rows
}

// cursor is the selected service's row: it stays selected when the order
// changes.
func (p *resources) cursor(rows []config.Service) int {
	return max(0, slices.IndexFunc(rows, func(s config.Service) bool { return s.Key() == p.sel }))
}

func (p *resources) key(m *Model, msg tea.KeyMsg) tea.Cmd {
	k := msg.String()
	rows := p.rows(m)
	cur := p.cursor(rows)
	if c, ok := listNav(k, cur, len(rows), p.listH-1); ok {
		if len(rows) > 0 {
			p.sel = rows[c].Key()
		}
		return nil
	}
	switch k {
	case "q", "ctrl+g", "esc":
		m.resources, m.mode = nil, modeList
		return m.refreshCmd()
	case "g":
		m.setMsg("Refreshed")
		return m.refreshCmd()
	case "s":
		p.sort = (p.sort + 1) % len(resourceSorts)
		m.setMsg("Sorted by %s", resourceSorts[p.sort])
		return nil
	case "m", "c", "enter":
	default:
		m.setErr("%s is undefined in Resources (q to go back)", emacsKey(k))
		return nil
	}
	if len(rows) == 0 {
		m.setErr("No service selected")
		return nil
	}
	svc := rows[cur]
	switch k {
	case "m":
		return m.setMemoryLimit(svc)
	case "c":
		return m.setCPULimit(svc)
	}
	cmd := m.openOverview(svc)
	m.pager.back = modeResources
	return cmd
}

func (p *resources) view(m *Model, w, h int) string {
	rows := p.rows(m)
	var mem uint64
	var cpu float64
	for _, s := range rows {
		mem += p.usage[s.Key()].Memory
		cpu += p.cpu[s.Key()]
	}
	left := []string{}
	if !p.at.IsZero() {
		left = append(left, sDim.Render(fmt.Sprintf("%s: %s, %.0f%% CPU", plural(len(rows), "service"), humanBytes(mem), cpu)))
	}
	if p.err != nil {
		left = append(left, sRed.Render(trunc(p.err.Error(), w/3)))
	}
	var b strings.Builder
	b.WriteString(topBar(w, "Resources", left, sDim.Render(p.computer)) + "\n")
	switch {
	case len(rows) == 0:
		return b.String() + gutter + sDim.Render("No tracked services.")
	case p.at.IsZero():
		return b.String() + gutter + sDim.Render("Loading…")
	}

	unitW := len("SERVICE")
	for _, s := range rows {
		unitW = max(unitW, ansi.StringWidth(s.Unit))
	}
	unitW = min(unitW, max(12, w/3))
	cols := []int{5, 8, 8, 8, 9, 8, 6}
	line := func(unit string, cells ...string) string {
		for i, c := range cells {
			unit += colGap + pad(c, cols[i])
		}
		return unit
	}
	mark := func(i int, t string) string { // the column it's sorted by
		if i == p.sort {
			return t + " ▾"
		}
		return t
	}
	b.WriteString(sHeader.Render(gutter+line(pad("SERVICE", unitW), "SCOPE", mark(0, "MEMORY"), "AT MOST", "LIMIT", mark(1, "CPU"), "LIMIT", "TASKS")) + "\n")

	cur := p.cursor(rows)
	detail := p.detail(m, rows[cur], w)
	h -= 3 // title, separator, column header
	p.listH = max(1, min(len(rows), h-len(detail)))
	p.offset = scrollTo(cur, p.offset, p.listH, len(rows))
	for i := p.offset; i < p.offset+p.listH; i++ {
		s := rows[i]
		u := p.usage[s.Key()]
		unit := pad(s.Unit, unitW)
		if i == cur {
			unit = sHighlight.Render(unit)
		}
		now := sDim.Render("-")
		if c, ok := p.cpu[s.Key()]; ok {
			now = fmt.Sprintf("%.1f%%", c)
		}
		dash := func(s string) string {
			if s == "" {
				return sDim.Render("-")
			}
			return s
		}
		quota, tasks := "", ""
		if u.CPUQuota > 0 {
			quota = fmt.Sprintf("%d%%", u.CPUQuota)
		}
		if u.Tasks > 0 {
			tasks = fmt.Sprint(u.Tasks)
		}
		b.WriteString(trunc(cursorMark(i == cur)+line(unit, scopeLabel(s.Scope), memoryCell(u), dash(bytesOrNone(u.MemoryPeak)), dash(bytesOrNone(u.MemoryMax)),
			now, dash(quota), dash(tasks)), w) + "\n")
	}
	b.WriteString(strings.Join(detail, "\n"))
	return b.String()
}

// memoryCell is the memory in use, colored when it's close to the limit.
func memoryCell(u systemd.Usage) string {
	s := bytesOrNone(u.Memory)
	switch {
	case s == "":
		return sDim.Render("-")
	case u.MemoryMax > 0 && u.Memory >= u.MemoryMax/20*19:
		return sRed.Render(s)
	case u.MemoryMax > 0 && u.Memory >= u.MemoryMax/5*4:
		return sYellow.Render(s)
	}
	return s
}

// detail says in words what the selected service uses.
func (p *resources) detail(m *Model, s config.Service, w int) []string {
	out := []string{rule(w), unitTitle(s.Unit, m.status[s.Key()].Description, w)}
	u := p.usage[s.Key()]
	if u.Memory == 0 && u.CPU == 0 {
		return append(out, gutter+"It isn't running, or systemd doesn't measure what it uses.")
	}
	mem := "It uses " + humanBytes(u.Memory) + " of memory"
	if u.MemoryPeak > 0 {
		mem += ", and " + humanBytes(u.MemoryPeak) + " at most since it started"
	}
	mem += "."
	if u.MemoryMax > 0 {
		mem += fmt.Sprintf(" Its limit is %s (%d%% used); above it, the system kills it.", humanBytes(u.MemoryMax), u.Memory*100/u.MemoryMax)
	}
	cpu := "It has used " + runDur(u.CPU) + " of CPU time since it started."
	if u.CPUQuota > 0 {
		cpu += fmt.Sprintf(" Its limit is %d%% of one CPU; above it, it's slowed down.", u.CPUQuota)
	}
	return append(out, wrapLines([]string{mem, cpu}, w)...)
}
