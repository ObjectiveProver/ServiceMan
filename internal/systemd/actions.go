package systemd

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"serviceman/internal/config"
)

// userScript runs a script for the user manager. It reads its values from
// env, so they are never parsed by the shell.
func userScript(env []string, s string) *exec.Cmd {
	c := exec.Command("sh", "-ec", s)
	c.Env = append(os.Environ(), env...)
	return c
}

// privCmds builds the commands for a script body that runs systemctl (ctl).
// User units, and root, get only quick, which runs it directly. Otherwise
// quick runs it with sudo -n (never asks), and interactive, the fallback when
// sudo wants a password, says what it's doing (label) and may ask for it.
func privCmds(scope config.Scope, label string, env []string, body func(ctl string) string) (quick, interactive *exec.Cmd) {
	if scope == config.User || IsRoot() {
		return userScript(env, body(ctl(scope))), nil
	}
	return userScript(env, body("sudo -n systemctl")),
		ShellScript(`printf 'serviceman: %s (sudo)\n' "$SERVICEMAN_LABEL"`+"\n"+body("sudo systemctl"),
			append(env, "SERVICEMAN_LABEL="+label)...)
}

// ActionCmds runs systemctl verb on a unit: a quick, non-interactive command
// and (for system units when not root) an interactive fallback that may ask
// for a sudo password.
func ActionCmds(scope config.Scope, verb, unit string) (quick, interactive *exec.Cmd) {
	return privCmds(scope, "systemctl "+verb+" "+unit, []string{"SERVICEMAN_UNIT=" + unit},
		func(ctl string) string { return ctl + " " + verb + ` -- "$SERVICEMAN_UNIT"` })
}

// quickTimeout is how long RunQuick waits.
var quickTimeout = 90 * time.Second

// RunQuick runs a quick command. needsAuth is true when sudo wanted a password.
func RunQuick(cmd *exec.Cmd) (needsAuth bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), quickTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, cmd.Path, cmd.Args[1:]...)
	c.Env = cmd.Env
	c.WaitDelay = 100 * time.Millisecond // systemctl may outlive the shell that ran it
	_, err = run(c)
	if ctx.Err() != nil {
		return false, fmt.Errorf("not done after %.0f s, but systemd carries on with it", quickTimeout.Seconds())
	}
	if err != nil {
		m := strings.ToLower(err.Error())
		if strings.Contains(m, "password is required") || strings.Contains(m, "terminal is required") ||
			strings.Contains(m, "interactive authentication") {
			return true, err
		}
	}
	return false, err
}

// DaemonReloadCmds reloads the systemd manager of the scope.
func DaemonReloadCmds(scope config.Scope) (quick, interactive *exec.Cmd) {
	return privCmds(scope, "systemctl daemon-reload", nil,
		func(ctl string) string { return ctl + " daemon-reload" })
}

// RemoveUnitCmd stops and disables a user unit, deletes its unit file and
// drop-in directory when they live in the user unit directory (never vendor
// files), and reloads the user manager.
func RemoveUnitCmd(unit, fragmentPath string) *exec.Cmd {
	dir := UserUnitDir()
	file := filepath.Join(dir, unit)
	if fragmentPath != "" && filepath.Dir(fragmentPath) == dir {
		file = fragmentPath
	}
	env := []string{"SERVICEMAN_UNIT=" + unit, "SERVICEMAN_FILE=" + file, "SERVICEMAN_DROPINS=" + filepath.Join(dir, unit+".d")}
	return userScript(env, `systemctl --user disable --now -- "$SERVICEMAN_UNIT" || true
rm -f -- "$SERVICEMAN_FILE"
rm -rf -- "$SERVICEMAN_DROPINS"
systemctl --user daemon-reload
systemctl --user reset-failed -- "$SERVICEMAN_UNIT" 2>/dev/null || true`)
}

// EnvFileDropInPath is the drop-in ServiceMan writes for M-x "Set env file".
func EnvFileDropInPath(unit string) string {
	return filepath.Join(UserUnitDir(), unit+".d", "env-file.conf")
}

// SetEnvFileCmd writes (or, for an empty path, removes) a drop-in that adds
// EnvironmentFile=path to a user unit, then runs systemctl daemon-reload.
// The unit file itself is left alone; the service picks the variables up on
// its next (re)start.
func SetEnvFileCmd(unit, path string) *exec.Cmd {
	file := EnvFileDropInPath(unit)
	content := "# Written by ServiceMan (M-x \"Set env file\")\n[Service]\nEnvironmentFile=" + path + "\n"
	env := []string{"SERVICEMAN_FILE=" + file, "SERVICEMAN_DIR=" + filepath.Dir(file), "SERVICEMAN_CONTENT=" + content}
	if path == "" {
		return userScript(env, `rm -f -- "$SERVICEMAN_FILE"
systemctl --user daemon-reload`)
	}
	return userScript(env, `mkdir -p -- "$SERVICEMAN_DIR"
printf '%s' "$SERVICEMAN_CONTENT" > "$SERVICEMAN_FILE"
systemctl --user daemon-reload`)
}

// SetPropertyCmd changes a setting of a user service, for the running one and
// for good. An empty value takes the setting away.
func SetPropertyCmd(unit, property, value string) *exec.Cmd {
	return userScript([]string{"SERVICEMAN_UNIT=" + unit, "SERVICEMAN_SETTING=" + property + "=" + value},
		`systemctl --user set-property -- "$SERVICEMAN_UNIT" "$SERVICEMAN_SETTING"`)
}

// RestartFailedCmds starts units that have failed again. Their count of
// starts is cleared first: systemd may have given up on them.
func RestartFailedCmds(scope config.Scope, units []string) (quick, interactive *exec.Cmd) {
	return privCmds(scope, "systemctl restart "+strings.Join(units, " "), []string{"SERVICEMAN_UNITS=" + strings.Join(units, " ")},
		func(ctl string) string {
			return "set -f\n" + ctl + " reset-failed -- $SERVICEMAN_UNITS\n" + ctl + " restart -- $SERVICEMAN_UNITS"
		})
}

// OwnDropIns are the ones of a user unit's drop-ins that are for it alone and
// that this user made: by hand, with ServiceMan, or with systemctl
// set-property. The others belong to packages, or to several units.
func OwnDropIns(unit string, dropIns []string) []string {
	var own []string
	for _, f := range dropIns {
		for _, dir := range []string{UserUnitDir(), filepath.Join(filepath.Dir(UserUnitDir()), "user.control")} {
			if filepath.Dir(f) == filepath.Join(dir, unit+".d") {
				own = append(own, f)
			}
		}
	}
	return own
}

// RemoveFilesCmd deletes files of user units, and their directories when
// nothing else is in them, and reloads the user manager.
func RemoveFilesCmd(files []string) *exec.Cmd {
	c := userScript(nil, `for f; do
  rm -f -- "$f"
  rmdir -- "$(dirname -- "$f")" 2>/dev/null || true
done
systemctl --user daemon-reload`)
	c.Args = append(append(c.Args, "sh"), files...)
	return c
}
