package systemd

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"serviceman/internal/config"
)

func TestShowDetail(t *testing.T) {
	fakeBin(t, "systemctl", `cat <<'X'
Description=Web
ActiveState=active
NRestarts=2
ExecStart={ path=/opt/web ; argv[]=/opt/web serve --dir /a b ; ignore_errors=no ; start_time=[n/a] ; pid=0 }
ExecStart={ path=/bin/true ; argv[]=/bin/true ; ignore_errors=yes ; pid=0 }
User=www
WorkingDirectory=!/srv/web
Environment=A=1 "TOKEN=x y=z" "Q=say \"hi\""
Restart=on-failure
RestartUSec=5s
StartLimitBurst=5
StartLimitIntervalUSec=10s
Requires=db.service system.slice basic.target
BindsTo=srv.mount db.service
After=sysinit.target db.service
WantedBy=multi-user.target
MemoryCurrent=1048576
MemoryPeak=2097152
MemoryMax=infinity
CPUUsageNSec=1500000000
CPUQuotaPerSecUSec=1s 500ms
TasksCurrent=[not set]
X`)
	d, err := ShowDetail(config.User, "web.service")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string][2]string{
		"commands":  {strings.Join(d.Commands, "|"), "/opt/web serve --dir /a b|/bin/true"},
		"variables": {strings.Join(d.EnvNames, "|"), "A|TOKEN|Q"},
		"needs":     {strings.Join(d.Needs, "|"), "db.service|srv.mount"},
		"after":     {strings.Join(d.After, "|"), "db.service"},
		"needed by": {strings.Join(d.NeededBy, "|"), "multi-user.target"},
		"directory": {fmt.Sprint(d.WorkingDir, d.DirOptional), "/srv/webtrue"},
		"restart":   {d.Restart + " " + d.RestartWait + " " + d.StartLimitEvery, "on-failure 5s 10s"},
	} {
		if c[0] != c[1] {
			t.Errorf("%s: %q, want %q", name, c[0], c[1])
		}
	}
	if d.Description != "Web" || d.NRestarts != 2 || d.StartLimit != 5 {
		t.Errorf("%+v", d)
	}
	if want := (Usage{Memory: 1 << 20, MemoryPeak: 2 << 20, CPU: 1500 * time.Millisecond, CPUQuota: 150}); d.Usage != want {
		t.Errorf("usage %+v, want %+v", d.Usage, want)
	}
}

func TestCPUQuota(t *testing.T) {
	for v, want := range map[string]int{"infinity": 0, "": 0, "500ms": 50, "1s": 100, "1s 500ms": 150, "10ms": 1, "1min 4s": 6400, "333.333ms": 33} {
		if got := parseUsage(properties{"CPUQuotaPerSecUSec": {v}}).CPUQuota; got != want {
			t.Errorf("%q: %d%%, want %d%%", v, got, want)
		}
	}
}

func TestParseListening(t *testing.T) {
	out := `udp   UNCONN 0      0            0.0.0.0:5353       0.0.0.0:*    users:(("web",pid=12,fd=9))
tcp   LISTEN 0      4096       127.0.0.1:8080       0.0.0.0:*    users:(("web",pid=12,fd=3),("web",pid=13,fd=3))
tcp   LISTEN 0      4096       127.0.0.1:9090       0.0.0.0:*    users:(("other",pid=120,fd=3))
tcp   LISTEN 0      4096         0.0.0.0:22         0.0.0.0:*
`
	if got := parseListening(out, []int{12, 13}); !slices.Equal(got, []string{"udp 0.0.0.0:5353", "tcp 127.0.0.1:8080"}) {
		t.Errorf("%q", got)
	}
}

func TestCgroupPIDs(t *testing.T) {
	b, err := os.ReadFile("/proc/self/cgroup")
	group, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "0::")
	if err != nil || !ok || strings.Contains(group, "\n") {
		t.Skip("no single control group")
	}
	if _, err := os.Stat(filepath.Join("/sys/fs/cgroup", group, "cgroup.procs")); err != nil {
		t.Skip(err)
	}
	if group != "/" && !slices.Contains(cgroupPIDs(group), os.Getpid()) {
		t.Errorf("this process isn't in %s", group)
	}
	if got := cgroupPIDs(""); got != nil {
		t.Errorf("no group: %v", got)
	}
}
