package systemd

import (
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"serviceman/internal/config"
)

// Level is how serious a journal message is.
type Level int

const (
	LevelAny Level = iota
	LevelWarning
	LevelError
)

var (
	reErr  = regexp.MustCompile(`(?i)\b(error|err|fail(ed|ure)?|fatal|panic|crit(ical)?|emerg|alert|exception|traceback)\b`)
	reWarn = regexp.MustCompile(`(?i)\b(warn(ing)?|deprecated)\b`)
)

// TextLevel is how serious a message is by its words.
func TextLevel(s string) Level {
	switch {
	case reErr.MatchString(s):
		return LevelError
	case reWarn.MatchString(s):
		return LevelWarning
	}
	return LevelAny
}

// Level is the more serious of the journal's priority and what the text says:
// what a program just prints has the same priority whatever it's about.
func (l LogLine) Level() Level {
	switch {
	case l.priority <= 3:
		return LevelError
	case l.priority == 4:
		return max(LevelWarning, TextLevel(l.Text))
	}
	return TextLevel(l.Text)
}

// LogQuery selects the journal messages to show.
type LogQuery struct {
	Services     []config.Service
	Level        Level  // the least serious to show
	Since, Until string // as journalctl takes them ("" for no limit)
	Boot         string // "0" is since the computer started, "-1" the time before ("" for any)
}

// Live reports whether new messages can still turn up.
func (q LogQuery) Live() bool { return q.Until == "" && (q.Boot == "" || q.Boot == "0") }

const (
	recentLines = 1000
	// MaxLogLines is the most messages a query looks at.
	MaxLogLines = 20000
)

// Cmd is the journalctl that prints the messages, for a LogFormatter. It
// follows the journal when the query is live. Without a time or a level it
// starts with the last 1000 messages, else with the last MaxLogLines.
func (q LogQuery) Cmd() *exec.Cmd {
	n := MaxLogLines
	if q.Since == "" && q.Until == "" && q.Boot == "" && q.Level == LevelAny {
		n = recentLines
	}
	args := []string{"-q", "--no-pager", "-o", "json", "-n", strconv.Itoa(n),
		"--output-fields=MESSAGE,PRIORITY,SYSLOG_IDENTIFIER,_COMM,_PID,UNIT,USER_UNIT,_SYSTEMD_UNIT,_SYSTEMD_USER_UNIT"}
	if q.Live() {
		args = append(args, "-f")
	}
	if q.Since != "" {
		args = append(args, "--since="+q.Since)
	}
	if q.Until != "" {
		args = append(args, "--until="+q.Until)
	}
	if q.Boot != "" {
		args = append(args, "--boot="+q.Boot)
	}
	for _, s := range q.Services {
		if s.Scope == config.User {
			args = append(args, "--user-unit="+s.Unit)
		} else {
			args = append(args, "--unit="+s.Unit)
		}
	}
	return exec.Command("journalctl", args...)
}

var relativeTime = regexp.MustCompile(`^\d+ *[a-z]+( *\d+ *[a-z]+)*$`)

// ParseTimeRange reads "from" or "from..to", each a time as journalctl takes
// it, or how long ago: "1h".
func ParseTimeRange(s string) (since, until string) {
	since, until, _ = strings.Cut(s, "..")
	for _, t := range []*string{&since, &until} {
		*t = strings.TrimSpace(*t)
		if relativeTime.MatchString(*t) {
			*t = "-" + *t
		}
	}
	return since, until
}

// LogFormatter turns the output of a LogQuery's Cmd into lines of text.
type LogFormatter struct {
	q     LogQuery
	unitW int
	boot  string
}

func NewLogFormatter(q LogQuery) *LogFormatter {
	f := &LogFormatter{q: q}
	for _, s := range q.Services {
		f.unitW = max(f.unitW, len(shortUnit(s.Unit)))
	}
	f.unitW = min(f.unitW, 24)
	return f
}

func shortUnit(u string) string { return strings.TrimSuffix(u, ".service") }

// Lines are the lines to show for one line of output: none when the message
// isn't serious enough. With one service they name the program, like
// journalctl does; with several, the service.
func (f *LogFormatter) Lines(out string) []string {
	l, ok := parseLogLine([]byte(out))
	if !ok {
		return []string{out} // journalctl's own words, such as an error
	}
	if f.q.Level != LevelAny && l.Level() < f.q.Level {
		return nil
	}
	var lines []string
	if f.boot != "" && l.boot != f.boot {
		lines = append(lines, "—— The computer restarted ——")
	}
	f.boot = l.boot

	first := func(keys ...string) string {
		for _, k := range keys {
			if v := l.fields[k]; v != "" {
				return v
			}
		}
		return "-"
	}
	var who string
	if len(f.q.Services) == 1 {
		who = first("SYSLOG_IDENTIFIER", "_COMM")
		if pid := l.fields["_PID"]; pid != "" {
			who += "[" + pid + "]"
		}
	} else {
		// systemd's messages about a unit name it in USER_UNIT or UNIT.
		who = shortUnit(first("USER_UNIT", "UNIT", "_SYSTEMD_USER_UNIT", "_SYSTEMD_UNIT"))
		who = ansi.Truncate(who, f.unitW, "…")
	}
	// The text gets its color from its words; a tag says what only the
	// priority does, as in the log files.
	if tag := map[Level]string{LevelWarning: " <WARN>", LevelError: " <ERR>"}[l.Level()]; TextLevel(l.Text) < l.Level() {
		who += tag
	}
	who += ":"
	if len(f.q.Services) > 1 {
		who += strings.Repeat(" ", max(0, f.unitW+1-ansi.StringWidth(who)))
	}
	text := strings.ReplaceAll(strings.TrimRight(ansi.Strip(l.Text), "\n"), "\r", "")
	for i, t := range strings.Split(text, "\n") {
		if i == 0 {
			t = l.Time.Format(time.DateTime) + " " + who + " " + t
		} else {
			t = "    " + t
		}
		lines = append(lines, t)
	}
	return lines
}
