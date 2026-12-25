package systemd

import (
	"strings"
	"testing"

	"serviceman/internal/config"
)

func TestShowSecurity(t *testing.T) {
	fakeBin(t, "systemd-analyze", `case "$*" in
*gone*) echo "Unit gone.service not found, cannot analyze." >&2; exit 1 ;;
"--user security --no-pager --json=short -- web.service") echo '[{"set":false,"name":"PrivateTmp=","description":"Shares /tmp","exposure":"0.2"},{"set":null,"name":"RemoveIPC=","description":"n/a","exposure":null},{"set":true,"name":"Delegate=","description":"No","exposure":null},{"set":false,"name":"User=","description":"Root: 1.0 BAD","exposure":"0.4"}]' ;;
"--user security --no-pager -- web.service") printf 'x User= Root: 1.0 BAD 0.4\n\n→ Overall exposure level for web.service: 9.4 UNSAFE X\n' ;;
esac`)
	s, err := ShowSecurity(config.User, "web.service")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range s.Checks {
		names = append(names, c.Name)
	}
	if s.Exposure != 9.4 || s.Rating != "UNSAFE" || strings.Join(names, " ") != "User= PrivateTmp= Delegate=" || !s.Checks[2].Good || s.Checks[0].Exposure != 0.4 {
		t.Errorf("%+v", s)
	}
	if _, err := ShowSecurity(config.System, "gone.service"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("a missing unit: %v", err)
	}
	if _, err := ShowSecurity(config.System, "odd.service"); err == nil {
		t.Error("no rating and no error")
	}
}
