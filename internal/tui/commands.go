package tui

import (
	"os"
	"os/exec"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"serviceman/internal/config"
	"serviceman/internal/systemd"
	"serviceman/internal/whodis"
)

// command is a named action, reachable by key, by M-x and, if it opens a
// screen, by C-x (screenGroups).
type command struct {
	name    string
	keys    string // space-separated bubbletea key names
	desc    string
	needSvc bool
	run     func(m *Model, s *config.Service) tea.Cmd
}

var commands []command

func init() {
	act := func(verb string) func(m *Model, s *config.Service) tea.Cmd {
		return func(m *Model, s *config.Service) tea.Cmd {
			q, i := systemd.ActionCmds(s.Scope, verb, s.Unit)
			return m.runSystemctl(q, i, verb+" "+s.Unit)
		}
	}
	commands = []command{
		{"Follow journal", "enter", "Show the service's journal live", true, func(m *Model, s *config.Service) tea.Cmd { return m.startLogStream(*s) }},
		{"Follow all journals", "", "Show the journals (logs) of all tracked services together, live; s there picks some of them", false, func(m *Model, _ *config.Service) tea.Cmd { return m.openAllJournals() }},
		{"Overview", "", "Show everything about the service on a page: its state, program, resources, files and dependencies", true, func(m *Model, s *config.Service) tea.Cmd { return m.openOverview(*s) }},
		{"Status", "i", "Show the service's systemd status", true, func(m *Model, s *config.Service) tea.Cmd { return m.showStatus(*s) }},
		{"Unit files", "", "Show the unit file and its overrides, to read (also of system services)", true, func(m *Model, s *config.Service) tea.Cmd { return m.showUnitFiles(*s) }},
		{"Security", "", "Show how much harm the service's program could do if it were broken into, by its unit file's settings", true, func(m *Model, s *config.Service) tea.Cmd { return m.showSecurity(*s) }},
		{"Why did it stop", "", "Say how the service's last run ended: its exit status, its last line, and what systemd did next", true, func(m *Model, s *config.Service) tea.Cmd { return m.whyStopped(*s) }},
		{"Start or stop", "s", "Start the service, or stop it if it's running", true, func(m *Model, s *config.Service) tea.Cmd {
			if systemd.IsRunning(m.status[s.Key()].ActiveState) {
				return act("stop")(m, s)
			}
			return act("start")(m, s)
		}},
		{"Start", "", "Start the service", true, act("start")},
		{"Stop", "", "Stop the service", true, act("stop")},
		{"Restart", "r", "Restart the service", true, act("restart")},
		{"Reload", "R", "Ask the service to reload its settings without restarting (ExecReload)", true, act("reload")},
		{"Toggle enable at boot", "", "Turn starting at boot on or off", true, func(m *Model, s *config.Service) tea.Cmd {
			verb := "enable"
			if st := m.status[s.Key()]; st.UnitFileState == "enabled" {
				verb = "disable"
			}
			return act(verb)(m, s)
		}},
		{"Reset failed", "", "Clear the service's failed state and its count of restarts, without starting it", true, func(m *Model, s *config.Service) tea.Cmd {
			if st, known := m.status[s.Key()]; known && st.ActiveState != "failed" {
				m.setMsg("%s isn't in a failed state", s.Unit)
				return nil
			}
			return m.resetFailed(*s)
		}},
		{"Restart failed services", "", "Start all tracked services that have failed again", false, func(m *Model, _ *config.Service) tea.Cmd { return m.restartFailed() }},
		{"Send signal", "", "Send a signal, such as HUP, to the service's main process", true, func(m *Model, s *config.Service) tea.Cmd { return m.sendSignal(*s) }},
		{"Mask", "", "Keep the service from being started by anything, until it's unmasked", true, func(m *Model, s *config.Service) tea.Cmd { return m.mask(*s) }},
		{"Unmask", "", "Let the service be started again after Mask", true, func(m *Model, s *config.Service) tea.Cmd { return m.unmask(*s) }},
		{"Edit service", "e", "Edit the service in a form (opens Emacs if the form can't show all its settings)", true, func(m *Model, s *config.Service) tea.Cmd { return m.openEditForm(*s) }},
		{"Edit unit file", "", "Edit the unit file in Emacs (for units installed by the system, edits an override file instead)", true, func(m *Model, s *config.Service) tea.Cmd { return m.edit(s, false, "") }},
		{"Edit override", "", "Edit the service's override file in Emacs", true, func(m *Model, s *config.Service) tea.Cmd { return m.edit(s, true, "") }},
		{"Remove overrides", "", "Delete the service's override files, such as its env file setting and limits (asks first)", true, func(m *Model, s *config.Service) tea.Cmd { return m.removeOverrides(*s) }},
		{"Check unit file", "", "Look for mistakes in the unit file and its overrides, such as misspelled settings or a missing program", true, func(m *Model, s *config.Service) tea.Cmd { return m.checkUnit(*s) }},
		{"Reload unit files", "", "Make systemd read the unit files again after they were changed (daemon-reload; e does this by itself)", true, func(m *Model, s *config.Service) tea.Cmd {
			q, i := systemd.DaemonReloadCmds(s.Scope)
			return m.runSystemctl(q, i, "systemctl daemon-reload ("+string(s.Scope)+")")
		}},
		{"View log file", "L", "Open the service's log file in Emacs", true, func(m *Model, s *config.Service) tea.Cmd {
			p := m.cfg.LogPath(*s)
			if _, err := os.Stat(p); err != nil {
				m.setErr("No log file at %s yet (ServiceMan daemon: %s — D turns it on)", p, m.daemonState)
				return nil
			}
			return m.editorCmd("view "+p, func(e string) *exec.Cmd { return systemd.ViewCmd(e, p) })
		}},
		{"Open URL", "", "Open the health-check URL in the browser (xdg-open)", true, func(m *Model, s *config.Service) tea.Cmd {
			u := m.urlOf(*s)
			if u == "" {
				return nil
			}
			if err := exec.Command("xdg-open", u).Start(); err != nil {
				m.setErr("xdg-open: %v — URL: %s", err, u)
			} else {
				m.setMsg("Opened %s", u)
			}
			return nil
		}},
		{"Copy URL", "", "Copy the health-check URL to the clipboard, also over SSH (if the terminal allows it)", true, func(m *Model, s *config.Service) tea.Cmd { return m.copyURL(*s) }},
		{"Check health now", "", "Ask the service's health-check URL now, and say what it answers", true, func(m *Model, s *config.Service) tea.Cmd { return m.checkHealth(*s) }},
		{"Set URL", "", "Set the URL that's checked to see if the service is healthy", true, func(m *Model, s *config.Service) tea.Cmd {
			svc := *s
			p := newPrompt("Health URL for "+svc.Unit+" (empty = none, auto = from "+whodis.Command+"): ", svc.URL)
			p.onSubmit = func(m *Model, v string) tea.Cmd {
				v = config.NormalizeURL(strings.TrimSpace(v))
				if m.updateService(svc, func(s *config.Service) { s.URL = v }) == nil {
					m.setMsg("URL for %s set to %q", svc.Unit, v)
				}
				return m.healthCmd()
			}
			m.prompt = p
			return nil
		}},
		{"Toggle logging", "l", "Turn saving this service's logs to a file on or off", true, func(m *Model, s *config.Service) tea.Cmd {
			svc := *s
			if m.updateService(svc, func(s *config.Service) { s.NoRecord = !s.NoRecord }) == nil {
				state := "on"
				if !svc.NoRecord {
					state = "off"
				}
				m.setMsg("Logging for %s: %s", svc.Unit, state)
			}
			return nil
		}},
		{"Track services", "t", "Pick existing systemd services to add to the list", false, func(m *Model, _ *config.Service) tea.Cmd { return m.openPicker() }},
		{"Problems", "", "List every unit that has failed, tracked or not, and why", false, func(m *Model, _ *config.Service) tea.Cmd { return m.openProblems() }},
		{"Timers", "", "List every timer: when it runs next, how its last run went, and a key to run it now", false, func(m *Model, _ *config.Service) tea.Cmd { return m.openTimers() }},
		{"History", "", "List what happened to the services: starts, stops, failures, deploys and outages (the daemon records them)", false, func(m *Model, _ *config.Service) tea.Cmd { return m.openHistory() }},
		{"Resources", "", "Show how much memory and CPU the services use, and their limits, live", false, func(m *Model, _ *config.Service) tea.Cmd { return m.openResources() }},
		{"Set memory limit", "", "Set how much memory the service may use; above it, the system kills it", true, func(m *Model, s *config.Service) tea.Cmd { return m.setMemoryLimit(*s) }},
		{"Set CPU limit", "", "Set how much of the CPU the service may use; above it, it's slowed down", true, func(m *Model, s *config.Service) tea.Cmd { return m.setCPULimit(*s) }},
		{"Toggle watching", "w", "Turn on or off restarting the service when its binary is replaced", true, func(m *Model, s *config.Service) tea.Cmd { return m.toggleWatch(*s) }},
		{"Edit app config", "C", "Open the app's own config file in Emacs", true, func(m *Model, s *config.Service) tea.Cmd {
			if m.systemRefused(*s) {
				return nil
			}
			if p, _ := m.appConfig(*s); p != "" {
				return m.editFile(p)
			}
			return m.setConfigPath(*s, true)
		}},
		{"Set config path", "", "Choose the app's own config file", true, func(m *Model, s *config.Service) tea.Cmd {
			if m.systemRefused(*s) {
				return nil
			}
			return m.setConfigPath(*s, false)
		}},
		{"Set watching path", "", "Watch a different file for changes (for example, a script run by an interpreter)", true, func(m *Model, s *config.Service) tea.Cmd { return m.setWatchPath(*s) }},
		{"Edit env file", "", "Open the service's env file in Emacs", true, func(m *Model, s *config.Service) tea.Cmd {
			if m.systemRefused(*s) {
				return nil
			}
			st := m.status[s.Key()]
			if len(st.EnvFiles) == 0 {
				m.setErr("%s has no .env file (M-x \"Set env file\" adds one)", s.Unit)
				return nil
			}
			p := st.EnvFiles[0]
			return m.editorCmd("edit "+config.Tilde(p), func(e string) *exec.Cmd { return systemd.EditEnvFileCmd(e, p) })
		}},
		{"Set env file", "", "Choose the env file with the service's secrets (default ~/.secrets/<binary>.env)", true, func(m *Model, s *config.Service) tea.Cmd { return m.setEnvFile(*s) }},
		{"Remove service", "", "Stop the service, turn off starting at boot, and delete its unit file (keeps the binary)", true, func(m *Model, s *config.Service) tea.Cmd {
			m.confirmRemove(*s)
			return nil
		}},
		{"New service", "c", "Create a service from a binary or any command and add it to the list", false, func(m *Model, _ *config.Service) tea.Cmd { return m.openBinPicker() }},
		{"Untrack", "ctrl+k d", "Remove the service from the list (the service itself is untouched)", true, func(m *Model, s *config.Service) tea.Cmd {
			svc := *s
			if m.updateConfig(func(c *config.Config) { c.Untrack(svc.Unit, svc.Scope) }) == nil {
				m.setMsg("Untracked %s (log files kept)", svc.Unit)
			}
			return nil
		}},
		{"Move up", "alt+p", "Move the service up in the list", true, func(m *Model, s *config.Service) tea.Cmd { return m.move(s, -1) }},
		{"Move down", "alt+n", "Move the service down in the list", true, func(m *Model, s *config.Service) tea.Cmd { return m.move(s, 1) }},
		{"Filter", "ctrl+s", "Show only the services that match the typed text", false, func(m *Model, _ *config.Service) tea.Cmd { return m.startFilter() }},
		{"Refresh", "g", "Update the status of all services now", false, func(m *Model, _ *config.Service) tea.Cmd {
			m.setMsg("Refreshed")
			return tea.Batch(m.refreshCmd(), m.healthCmd())
		}},
		{"Toggle daemon", "D", "Turn the ServiceMan daemon (logging and watching) on or off; press twice to restart it", false, func(m *Model, _ *config.Service) tea.Cmd { return m.toggleDaemon() }},
		{"Edit ServiceMan config", "", "Open ServiceMan's own config in Emacs, and use it once it's saved", false, func(m *Model, _ *config.Service) tea.Cmd { return m.editConfig() }},
		{"Run command", "alt+x", "Run a command by name", false, func(m *Model, _ *config.Service) tea.Cmd { return m.openPalette() }},
		{"Help", "? ctrl+h", "Show the keybindings", false, func(m *Model, _ *config.Service) tea.Cmd { return m.showHelp() }},
		{"Quit", "q", "Quit ServiceMan", false, func(m *Model, _ *config.Service) tea.Cmd { return m.quit() }},
	}
}

func runCommand(m *Model, c command) tea.Cmd {
	s := m.selected()
	if c.needSvc && s == nil {
		m.setErr("No service selected")
		return nil
	}
	return c.run(m, s)
}
