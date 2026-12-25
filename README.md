# ServiceMan

A terminal UI for a chosen set of systemd services: self-written apps plus any others
worth following. It saves their logs to files and can restart them when a new binary is
deployed. Navigation uses Emacs keys.

---

<img width="1090" height="820" alt="image" src="https://github.com/user-attachments/assets/da6db6dc-f003-4cef-8f4d-144613855027" />

---

## Quick start

```
make build                   # on the build machine (needs Go): a static ./serviceman
make install                 # copies it to ~/.local/bin/serviceman and installs ~/.config/serviceman/config.json
serviceman daemon install    # starts the ServiceMan daemon (logging + watching)
serviceman                   # opens the TUI
```

- `make install` never builds, so the machine it runs on needs only `make` and the built
  `serviceman`, not Go: build on another machine and copy the checkout (or the binary)
  over.
- If a config already exists, `make install` asks whether to **update** it with new
  settings (default), **keep** it as it is, or **replace** it (a backup is saved first).
- `make uninstall` removes ServiceMan; see [Uninstalling](#uninstalling).

## What it does

- Shows only the tracked services, with their state, boot setting and health.
- Creates and edits user units through a form, with an optional preview of the unit file.
- Follows a service's journal live and saves its logs to files.
- **Watching:** restarts a service when its binary is replaced, so a deploy is just
  `make install` or `go build -o ~/.local/bin/app`.
- Polls a health-check URL per service.

---

<img width="1327" height="927" alt="image" src="https://github.com/user-attachments/assets/19b36ffe-bab1-4be6-94b8-9b18aa2f5be2" />

---

## Common tasks

| Want to…                              | How                                               |
|---------------------------------------|---------------------------------------------------|
| Track existing services               | `t`, or `serviceman track nginx myapp`            |
| Run a binary from `~/.local/bin`      | `c`, pick the binary, `C-c C-c` to install        |
| Run any other command as a service    | `c`, then **Custom command or path**              |
| Edit a service                        | `e`, then `C-c C-c` to save                       |
| Watch logs live                       | `RET`, or `C-x l` for all services together       |
| Find what went wrong last night       | `l` (level) and `t` (time) in the journal         |
| Restart it on every deploy            | `w` (watching on)                                 |
| Check that a web service is up        | `M-x` **Set URL**; the HEALTH column shows it     |
| See everything about a service        | `C-x o`                                           |
| Find out why a service stopped        | `M-x` **Why did it stop**                         |
| See everything that has failed        | `C-x p`                                           |
| See what runs on a timer              | `C-x t`; `r` there runs it now                    |
| See what happened while away          | `C-x h`                                           |
| See what uses the memory and the CPU  | `C-x r`; `m` and `c` there set limits             |
| Start everything that failed again    | `M-x` **Restart failed services**                 |
| Look for mistakes in a unit file      | `M-x` **Check unit file**                         |
| Give a service its secrets            | `M-x` **Set env file**                            |
| Open the app's own config             | `M-x` **Edit app config**                         |

ServiceMan creates and edits only **user** units (no sudo). System units can be tracked,
started, stopped and restarted, but not edited; ServiceMan asks for the sudo password when
it needs it.

## Keys

<img width="1256" height="927" alt="image" src="https://github.com/user-attachments/assets/296f3e15-f01d-4dfa-954f-92577d3d0d31" />


| Key              | Does                                   |
|------------------|----------------------------------------|
| `C-n` / `C-p`    | Next / previous                        |
| `C-s`            | Filter                                 |
| `C-g`            | Cancel                                 |
| `t`              | Track existing services                |
| `c`              | Create a service                       |
| `e`              | Edit the service                       |
| `s`              | Start / stop                           |
| `r`              | Restart                                |
| `RET`            | Follow the journal                     |
| `w`              | Watching on / off                      |
| `D`              | ServiceMan daemon on / off             |
| `C-c C-c`        | Save (in the New / Edit Service form)  |
| `C-x`            | Menu of screens                        |
| `q`              | Quit                                   |

- **`M-x` runs any command**: type to find it by name.
- **`C-x` opens a screen** with one more letter, from the services list or from another
  screen such as the journal. Its menu lists the letters. Small letters are ServiceMan's own
  screens, such as `C-x p` for what has failed; capital letters open a file in Emacs, such as
  `C-x U` for the unit file.
- `?` lists all keys. `ESC` works as Meta (`ESC x` = `M-x`).

## A service in detail

**`C-x o`** shows a service on one page, and keeps it up to date: its state and how its last
run ended, its command, user, variables (only their names) and what systemd does when it
stops, the ports it listens on, its memory and CPU use with their limits, its files, and the
units it depends on. It also says when the program's file was replaced after the service
started, so a restart would run the new one. `i` still shows systemd's own status.

For system services, the ports and the replaced program are only known to root.

- **`C-x u`** shows the unit file and its overrides, also for system services.
- **`C-x s`** shows systemd's rating of how much harm the service's program could do if it
  were broken into, from 0 to 10, and the settings that would lower it, the biggest first.
  The rating is too strict with user services, since it counts what only root can do. Not
  every setting works for them either: with some, such as `CapabilityBoundingSet=`, they
  don't start, so try them one at a time.

## Journals

- `RET` follows the selected service's journal, and **`C-x l`** the journals of all tracked
  services together, each line with its service's name.
- Each filter has a key, and the top bar shows the ones that are on:

| Key | Shows                                                                                |
|-----|--------------------------------------------------------------------------------------|
| `l` | Everything, warnings and errors, or only errors                                      |
| `t` | A time range: `1h`, `14:30`, `yesterday`, `2026-12-24 03:00`, or from..to: `3h..2h`  |
| `b` | Any boot, only since the computer started, or the time before that                   |
| `s` | The services whose names contain any of the words; empty for all the tracked ones    |

- The level counts what a line says (`error`, `failed`, `panic`, `warning`…) as well as its
  priority, because everything a program just prints has the same priority.

## When something fails

- **The top bar says how many units have failed**, such as `2 failed (C-x p)`, and nothing
  when none has. It counts every unit of the user's and the system's systemd, also timers,
  mounts and services that aren't tracked.
- **Problems (`C-x p`)** lists them, with the reason and the end of the journal for the
  selected one. `r` restarts a unit, `d` clears its failed state and takes it off the list.
- **`M-x` Why did it stop** says how the selected service's last run ended, also when it's
  running again:

  ```
  web.service stopped 3h 20m ago (14:40), 0.2s after starting: exited with status 1.
  Its last line: cannot open config: permission denied
  systemd restarted it 3 times, then gave up.
  ```

- For system services, the journal's part of the answer needs membership of the
  `systemd-journal` group (or `adm`).

## Timers

- **Timers (`C-x t`)** lists every timer of the user's and the system's systemd: when it
  runs next, when it last ran, how that went, and its schedule in words. The ones that are
  off come last. It opens on the selected service's timer, if it has one.
- `r` runs the timer's service now, `s` turns the timer on or off (also for the next times
  the system starts), and `RET` opens the service's journal.
- **In the services list**, a service that a timer starts shows its next run, such as
  `◷ next 03:00`, instead of looking stopped. If its last run failed, it shows that.

## History

**`C-x h`** lists what happened to the tracked services, the latest first: starts, stops,
restarts, failures with their reason, deploys, and the times they stopped answering at their
health URL. `C-s` filters, such as `web failed` or `dec 25`, and `RET` opens the service's
journal around the event. The lower part counts the last week's failures, deploys and
outages.

- The ServiceMan daemon writes it down, so only what happens while it's on is there in full.
  What it missed is filled in from systemd and the journal as far as they know it.
- A service that fails over and over gets one line that says so, not one for each time. Of
  the services that a timer starts, only failures are recorded, and the first run that works
  after one.
- For outages, the daemon asks each health URL once a minute, and every 5 seconds while it
  doesn't answer. An outage counts after two failed checks in a row, and not in the first
  30 seconds after a start.
- It's kept in `~/.local/state/serviceman/history.jsonl`, up to 1 MB (about 8000 events).

## Resources

**`C-x r`** shows how much memory and CPU each tracked service uses, live, with the most it
used since it started and its limits. `s` sorts by memory, by CPU, or as in the services list.

- `m` (or `M-x` **Set memory limit**) limits a user service's memory: `512M`, `2G`, or empty
  for no limit. The system kills a service that goes above it, and systemd starts it again if
  its unit says so.
- `c` (or `M-x` **Set CPU limit**) limits its CPU use, in percent of one CPU: with `50` it gets
  half of one, with `200` two. A service that needs more is slowed down.
- A limit applies at once, without a restart, and stays. systemd keeps it in an override file
  under `~/.config/systemd/user.control/`.

## Other commands

These have no key; `M-x` finds them by name.

- **Check health now** asks the service's URL and says what it answers. **Copy URL** puts the
  URL on the clipboard, also over SSH, if the terminal allows it (tmux needs
  `set -g set-clipboard on`).
- **Send signal** sends one, such as `HUP`, to the service's main process.
- **Mask** keeps a service from being started by anything, until **Unmask**. systemd can't
  mask a unit whose own file is in `~/.config/systemd/user` (or `/etc/systemd/system`).
- **Remove overrides** deletes a user service's override files, after asking: its env file
  setting, its limits, and what was edited over a unit installed by the system.
- **Edit ServiceMan config** opens the config in the editor. The new one is used once it's
  saved; with a mistake in it, the old one stays in use.

## The ServiceMan daemon

- A user service, `serviceman-daemon.service`, that does the logging and watching, and
  records the history.
- Turn it on with `serviceman daemon install` or `D` in the TUI.
- Logs go to `~/.local/share/serviceman/logs/<unit>.log` and are rotated by size.
- With watching on, it restarts the service when its binary is replaced (unless the
  service was stopped by hand) and the details pane shows whether the restart worked.

## Conventions

ServiceMan fills in sensible defaults for apps that follow these:

- Binaries live in `~/.local/bin`; `c` lists them.
- An app's own config lives in `~/.config/<binary>/`.
- An app's secrets live in `~/.secrets/<binary>.env`; the New Service form uses it
  as the service's .env file when it exists.
- A server with a `whodis` command is *autoconfigurable*. The command prints JSON
  describing the server; the format and the rules for both sides are defined by the
  [whodis contract](https://github.com/ObjectiveProver/whodis), of which ServiceMan reads
  version 1:

  ```json
  {"whodis": 1, "name": "app", "description": "App server", "args": [],
   "port": 10000, "health_path": "/health",
   "config_path": "~/.config/app/config.json", "port_file": "~/.local/state/app/port",
   "data_dir": "/srv/services/app", "env_file": null,
   "proxy": {"https": true, "password": true, "redirect_root": ""}}
  ```

  A value that isn't defined yet is `"pending"`: a server that picks its port on its
  first start answers `"port": "pending"` until then. A data directory or .env file that
  is pending is left empty in the forms, with a message that says so.

  The New Service list (`c`) and Track Services (`t`) mark it so, and list such
  binaries with the services. Picking it fills in the New Service form: description, arguments,
  data directory, health URL, app config and .env file. The data directory becomes the unit's
  `WorkingDirectory=-<dir>` and `RequiresMountsFor=<dir>`: the service starts only once its disk
  is mounted, and the `-` lets it start while the directory doesn't exist yet, so the server
  creates it on its first start. The Edit Service form fills in the ones left
  empty, and tracking an existing unit takes its health URL and app config. The health
  URL is `auto`: whenever it's checked, it's the one the server reports
  (`http://127.0.0.1:<port>/health`), so a server
  that picks its port on its first start is checked as soon as it has one (the HEALTH
  column says `no port` until then), and a port changed later is followed. `auto`
  works for any service whose binary has `whodis`, in the form, **Set URL**
  and `serviceman track --url auto`.
  Only binaries that contain the name `whodis` are asked (in Track Services,
  only user units outside the distribution's directories), so other programs are
  never run with an argument they don't know. Each binary is asked once, and again
  when it, its config file or its port file changes. One that gave no usable answer, such as
  a server whose config file can't be read, is asked again after 30 seconds.

<img width="1088" height="849" alt="image" src="https://github.com/user-attachments/assets/51d850a0-29af-466a-b29d-e48bf4183a3f" />

## Configuration

The config is `~/.config/serviceman/config.json`:

| Setting           | Meaning                                                        |
|-------------------|----------------------------------------------------------------|
| `editor`          | Editor command; empty uses Emacs (`emacsclient -t` if a server is running) |
| `bin_dir`         | Where `c` looks for binaries (`~/.local/bin`)                  |
| `log_dir`         | Where log files go                                             |
| `max_log_size_mb` | Rotate a log file at this size (20)                            |
| `max_log_files`   | Rotated files to keep (5)                                      |
| `services`        | Tracked services (managed by ServiceMan)                       |

```
serviceman config version    # the config's version vs. the current one
serviceman config update     # add new settings (never changes existing ones)
serviceman config path       # where the config is
serviceman config template   # the default config
```

## Command line

```
serviceman track [--user|--system] [--url URL] [--watch] [--config PATH] UNIT...
serviceman untrack UNIT...
serviceman list
serviceman daemon install | uninstall | status
serviceman paths             # config, log and state locations
```

## Uninstalling

```
make uninstall                                     # removes the daemon and the binary
rm -rf ~/.config/serviceman ~/.local/state/serviceman ~/.local/share/serviceman   # config, state, logs
```

Services that were tracked or created are left as they are.

## License

See [LICENSE](LICENSE).
