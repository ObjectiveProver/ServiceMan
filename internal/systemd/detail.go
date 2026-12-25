package systemd

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"serviceman/internal/config"
)

// Detail is what the Overview tells about a unit besides its Status.
type Detail struct {
	Status
	Usage
	Commands    []string // ExecStart= with its arguments
	User        string   // User= ("" for the manager's own)
	WorkingDir  string   // WorkingDirectory= ("" when it isn't set)
	DirOptional bool     // it starts without that directory too ("-" before it)
	EnvNames    []string // the variables Environment= sets; their values may be secret

	Restart         string // Restart=
	RestartWait     string // RestartSec=, e.g. "5s"
	StartLimit      int    // systemd gives up after this many starts…
	StartLimitEvery string // …in this time

	Replaced  bool     // the program's file was replaced after it started
	Listening []string // e.g. "tcp 127.0.0.1:8080"; only of processes this user can look into

	Needs, Wants, After, NeededBy []string
}

const detailProps = "ExecStart,User,WorkingDirectory,Environment,Restart,RestartUSec,StartLimitBurst,StartLimitIntervalUSec," +
	"Requires,Requisite,BindsTo,Wants,After,RequiredBy,RequisiteOf,BoundBy,WantedBy"

// ShowDetail looks up a unit's Detail.
func ShowDetail(scope config.Scope, unit string) (Detail, error) {
	sts, err := Show(scope, []string{unit})
	if err != nil {
		return Detail{}, err
	}
	blocks, err := showProperties(scope, []string{unit}, detailProps+","+usageProps)
	if err != nil {
		return Detail{}, err
	}
	d := Detail{Status: sts[unit]}
	if len(blocks) == 0 {
		return d, nil
	}
	p := blocks[0]
	d.Usage = parseUsage(p)
	for _, v := range p["ExecStart"] {
		if c := parseArgv(v); c != "" {
			d.Commands = append(d.Commands, c)
		}
	}
	d.User = p.first("User")
	// systemctl prints an optional directory as "!/dir". For user services
	// that's the home directory unless they set one.
	d.WorkingDir, d.DirOptional = strings.CutPrefix(p.first("WorkingDirectory"), "!")
	if home, _ := os.UserHomeDir(); d.DirOptional && d.WorkingDir == home {
		d.WorkingDir, d.DirOptional = "", false
	}
	for _, a := range splitQuoted(p.first("Environment")) {
		name, _, _ := strings.Cut(a, "=")
		d.EnvNames = append(d.EnvNames, name)
	}
	d.Restart, d.RestartWait = p.first("Restart"), p.first("RestartUSec")
	d.StartLimit, _ = strconv.Atoi(p.first("StartLimitBurst"))
	if d.StartLimitEvery = p.first("StartLimitIntervalUSec"); d.StartLimitEvery == "0" || d.StartLimitEvery == "infinity" {
		d.StartLimit, d.StartLimitEvery = 0, ""
	}
	units := func(keys ...string) []string {
		var out []string
		for _, k := range keys {
			for _, u := range strings.Fields(p.first(k)) {
				if !commonUnit(u) && !slices.Contains(out, u) {
					out = append(out, u)
				}
			}
		}
		slices.Sort(out)
		return out
	}
	d.Needs, d.Wants = units("Requires", "Requisite", "BindsTo"), units("Wants")
	d.After, d.NeededBy = units("After"), units("RequiredBy", "RequisiteOf", "BoundBy", "WantedBy")
	if d.MainPID > 0 {
		exe, _ := os.Readlink("/proc/" + strconv.Itoa(d.MainPID) + "/exe")
		d.Replaced = strings.HasSuffix(exe, " (deleted)")
		d.Listening = listening(cgroupPIDs(p.first("ControlGroup")))
	}
	return d, nil
}

// commonUnit reports whether nearly every unit depends on u, so it says
// nothing about one.
func commonUnit(u string) bool {
	switch u {
	case "basic.target", "sysinit.target", "-.mount", "systemd-journald.socket":
		return true
	}
	return strings.HasSuffix(u, ".slice")
}

// properties are a unit's properties as systemctl show prints them; the ones
// with several values have a line for each.
type properties map[string][]string

func (p properties) first(k string) string {
	if v := p[k]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// showProperties is systemctl show for several units, in their order.
func showProperties(scope config.Scope, units []string, props string) ([]properties, error) {
	if len(units) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), ShowTimeout)
	defer cancel()
	args := append(scopeArgs(scope), append([]string{"show", "--timestamp=unix", "-p", props, "--"}, units...)...)
	out, err := run(exec.CommandContext(ctx, "systemctl", args...))
	if err != nil {
		return nil, err
	}
	var res []properties
	for _, blk := range strings.Split(strings.TrimRight(out, "\n"), "\n\n") {
		p := properties{}
		for _, line := range strings.Split(blk, "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				p[k] = append(p[k], v)
			}
		}
		res = append(res, p)
	}
	return res[:min(len(res), len(units))], nil
}

// parseArgv is the command line in an ExecStart property value (see
// parseExecPath).
func parseArgv(v string) string {
	_, v, ok := strings.Cut(v, "argv[]=")
	if !ok {
		return ""
	}
	if i := strings.Index(v, " ; ignore_errors="); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}

// splitQuoted splits the value of a property such as Environment= at its
// spaces, except the ones inside quotes.
func splitQuoted(s string) []string {
	var out []string
	var b strings.Builder
	quoted, esc, any := false, false, false
	for _, r := range s {
		switch {
		case esc:
			b.WriteRune(r)
			esc = false
		case r == '\\':
			esc = true
		case r == '"':
			quoted, any = !quoted, true
		case r == ' ' && !quoted:
			if any {
				out = append(out, b.String())
			}
			b.Reset()
			any = false
		default:
			b.WriteRune(r)
			any = true
		}
	}
	if any {
		out = append(out, b.String())
	}
	return out
}

// cgroupPIDs are the processes in a control group and the ones below it.
func cgroupPIDs(group string) []int {
	if group == "" || group == "/" {
		return nil
	}
	var pids []int
	filepath.WalkDir(filepath.Join("/sys/fs/cgroup", group), func(p string, e os.DirEntry, err error) error {
		if err != nil || !e.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(filepath.Join(p, "cgroup.procs"))
		for _, f := range strings.Fields(string(b)) {
			if n, err := strconv.Atoi(f); err == nil {
				pids = append(pids, n)
			}
		}
		return nil
	})
	return pids
}

// listening are the ports that any of the processes listens on. ss names the
// processes only to their owner and root.
func listening(pids []int) []string {
	if len(pids) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), ShowTimeout)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "ss", "-H", "-tulnp").Output()
	return parseListening(string(out), pids)
}

var socketPID = regexp.MustCompile(`\bpid=(\d+)`)

func parseListening(out string, pids []int) []string {
	var res []string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 6 {
			continue
		}
		for _, m := range socketPID.FindAllStringSubmatch(line, -1) {
			pid, _ := strconv.Atoi(m[1])
			if s := f[0] + " " + f[4]; slices.Contains(pids, pid) && !slices.Contains(res, s) {
				res = append(res, s)
			}
		}
	}
	return res
}

// ------------------------------------------------------------------ usage

// Usage is what a unit uses of the computer, and its limits.
type Usage struct {
	Memory, MemoryPeak, MemoryMax uint64        // bytes; 0 = unknown, or no limit
	CPU                           time.Duration // in total since it started
	CPUQuota                      int           // the limit in percent of one CPU (0 = none)
	Tasks, TasksMax               uint64        // processes and threads
}

const usageProps = "ControlGroup,MemoryCurrent,MemoryPeak,MemoryMax,CPUUsageNSec,CPUQuotaPerSecUSec,TasksCurrent,TasksMax"

// ShowUsage is the Usage of several units of one scope, by unit.
func ShowUsage(scope config.Scope, units []string) (map[string]Usage, error) {
	blocks, err := showProperties(scope, units, usageProps)
	res := map[string]Usage{}
	for i, p := range blocks {
		res[units[i]] = parseUsage(p)
	}
	return res, err
}

func parseUsage(p properties) Usage {
	num := func(k string) uint64 { // "[not set]" and "infinity" are 0
		n, err := strconv.ParseUint(p.first(k), 10, 64)
		if err != nil || n == ^uint64(0) {
			return 0
		}
		return n
	}
	u := Usage{Memory: num("MemoryCurrent"), MemoryPeak: num("MemoryPeak"), MemoryMax: num("MemoryMax"),
		CPU: time.Duration(num("CPUUsageNSec")), Tasks: num("TasksCurrent"), TasksMax: num("TasksMax")}
	// A time per second: "500ms" is 50%, and "1s 500ms" 150%.
	var perSec time.Duration
	for _, f := range strings.Fields(p.first("CPUQuotaPerSecUSec")) {
		d, err := time.ParseDuration(strings.Replace(f, "min", "m", 1))
		if err != nil {
			return u
		}
		perSec += d
	}
	u.CPUQuota = int((perSec*100 + time.Second/2) / time.Second)
	return u
}

// ShowServicesUsage is ShowUsage for services of both scopes, by
// config.Service.Key. The error is the first one a scope gave.
func ShowServicesUsage(svcs []config.Service) (map[string]Usage, error) {
	res := map[string]Usage{}
	var first error
	for _, sc := range []config.Scope{config.System, config.User} {
		var units []string
		for _, s := range svcs {
			if s.Scope == sc {
				units = append(units, s.Unit)
			}
		}
		usage, err := ShowUsage(sc, units)
		first = cmp.Or(first, err)
		for u, v := range usage {
			res[config.Service{Unit: u, Scope: sc}.Key()] = v
		}
	}
	return res, first
}
