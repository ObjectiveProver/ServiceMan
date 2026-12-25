package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"serviceman/internal/config"
	"serviceman/internal/health"
	"serviceman/internal/history"
	"serviceman/internal/systemd"
	"serviceman/internal/watcher"
	"serviceman/internal/whodis"
)

const (
	recordEvery = 5 * time.Second
	// healthEvery is how often a service that answers is asked again. One
	// that doesn't is asked every time, so an outage has its real length.
	healthEvery = time.Minute
	// settle is how long a service gets after starting before not answering
	// counts as an outage.
	settle = 30 * time.Second
	// quickFail is the longest run that counts as failing right away, and
	// maxQuickFails how many of them in a row are recorded one by one.
	quickFail     = time.Minute
	maxQuickFails = 3
)

// recorder writes down what happens to the tracked services, by comparing
// their status with the one it saw before.
type recorder struct {
	path, statePath string
	boot            time.Time // when the computer started
	lastStop        func(config.Service, systemd.Status) (systemd.Stop, bool)
	infos           whodis.Cache

	mu      sync.Mutex
	svcs    []config.Service
	seen    map[string]*seen
	deploys map[string]span
	saved   string // the state file's content
}

type span struct{ from, to time.Time } // to is zero until it ends

// seen is what the recorder knows about a service. It's kept in a file, so
// that what happens while the daemon is off isn't missed.
type seen struct {
	Started  time.Time `json:"started,omitzero"` // the last run it knows of
	Stopped  time.Time `json:"stopped,omitzero"` // the last end of a run
	Running  bool      `json:"running,omitempty"`
	Waiting  bool      `json:"waiting,omitempty"`  // systemd was about to start it again
	Restarts int       `json:"restarts,omitempty"` // systemd's count then
	Failed   bool      `json:"failed,omitempty"`   // the last run did
	Quick    int       `json:"quick,omitempty"`    // runs in a row that failed right away
	Looping  bool      `json:"looping,omitempty"`  // it keeps failing, which has been recorded
	Down     time.Time `json:"down,omitzero"`      // since when it doesn't answer

	look     string // the status it looked at last
	bad      int    // checks in a row that failed
	badSince time.Time
	next     time.Time // when to check its health again
}

func newRecorder(path, statePath string) *recorder {
	r := &recorder{path: path, statePath: statePath, boot: bootTime(), seen: map[string]*seen{}, deploys: map[string]span{}}
	r.lastStop = func(s config.Service, st systemd.Status) (systemd.Stop, bool) {
		stop, ok, _, _ := systemd.LastStop(s.Scope, s.Unit, st)
		return stop, ok
	}
	if b, err := os.ReadFile(statePath); err == nil {
		json.Unmarshal(b, &r.seen)
		r.saved = string(b)
	}
	return r
}

// bootTime is when the computer started (zero when unknown).
func bootTime() time.Time {
	b, _ := os.ReadFile("/proc/stat")
	_, v, _ := strings.Cut(string(b), "\nbtime ")
	v, _, _ = strings.Cut(v, "\n")
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		return time.Unix(n, 0)
	}
	return time.Time{}
}

// track sets the services to record.
func (r *recorder) track(svcs []config.Service) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.svcs = slices.Clone(svcs)
}

func (r *recorder) run(ctx context.Context) {
	tick := time.NewTicker(recordEvery)
	defer tick.Stop()
	for {
		r.step(time.Now())
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// step looks at all the services once.
func (r *recorder) step(now time.Time) {
	r.mu.Lock()
	svcs := r.svcs
	r.mu.Unlock()
	if len(svcs) == 0 {
		return
	}
	status, _ := systemd.ShowServices(svcs) // a scope that gives an error is left out

	var events []history.Event
	var due []config.Service
	for _, s := range svcs {
		if st, ok := status[s.Key()]; ok {
			events = append(events, r.observe(s, st, now)...)
			if r.healthDue(s, st, now) {
				due = append(due, s)
			}
		}
	}
	res := health.CheckAll(due, func(s config.Service) string { return status[s.Key()].ExecPath }, &r.infos)
	for _, s := range due {
		if a, ok := res[s.Key()]; ok {
			events = append(events, r.answered(s, a, now)...)
		}
	}
	r.write(events)
	r.save(svcs)
}

func (r *recorder) write(events []history.Event) {
	if err := history.Append(r.path, events...); err != nil {
		log.Printf("history: %v", err)
	}
}

// save keeps what is known about the services, without the ones that aren't
// tracked any more.
func (r *recorder) save(svcs []config.Service) {
	for k := range r.seen {
		if !slices.ContainsFunc(svcs, func(s config.Service) bool { return s.Key() == k }) {
			delete(r.seen, k)
		}
	}
	b, err := json.MarshalIndent(r.seen, "", "  ")
	if err != nil || string(b) == r.saved {
		return
	}
	os.MkdirAll(filepath.Dir(r.statePath), 0o755)
	tmp := r.statePath + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil && os.Rename(tmp, r.statePath) == nil {
		r.saved = string(b)
	}
}

// observe compares a service's status with the last one, and returns what
// happened in between.
func (r *recorder) observe(s config.Service, st systemd.Status, now time.Time) (events []history.Event) {
	add := func(at time.Time, k history.Kind, detail string) {
		if at.IsZero() {
			at = now
		}
		events = append(events, history.Event{At: at, Unit: s.Unit, Scope: s.Scope, Kind: k, Detail: detail})
	}
	p := r.seen[s.Key()]
	first := p == nil
	if first {
		p = &seen{}
		r.seen[s.Key()] = p
	}

	started := st.RunStarted
	if started.IsZero() && st.ActiveState == "active" { // it has no main process
		started = st.Since
	}
	restarting := strings.HasPrefix(st.SubState, "auto-restart")
	running := systemd.IsRunning(st.ActiveState) && !restarting
	newRun := running && started.After(p.Started)

	if p.Looping && running && !newRun && now.Sub(started) > quickFail {
		add(started, history.Started, fmt.Sprintf("and it stays up, after it failed %d times", max(st.NRestarts, p.Quick)))
		p.Looping, p.Quick = false, 0
	}
	switch look := fmt.Sprint(st.ActiveState, restarting, started.Unix(), st.NRestarts, st.Changed.Unix()); {
	case look == p.look:
		return events
	case st.ActiveState == "deactivating", running && !newRun && st.ActiveState == "activating":
		return events // the next look shows how that turns out
	default:
		p.look = look
	}

	var stop systemd.Stop
	fresh := false
	if first || newRun || !running {
		var ok bool
		stop, ok = r.lastStop(s, st)
		// The same end can have two times: the journal's and systemd's.
		fresh = ok && !stop.Skipped && !stop.At.IsZero() && stop.At.Sub(p.Stopped).Abs() > time.Second && stop.At.After(p.Stopped)
	}
	timed := st.Type == "oneshot" || slices.ContainsFunc(st.TriggeredBy, func(u string) bool { return strings.HasSuffix(u, ".timer") })
	failed := fresh && stop.Result != "" && !stop.Asked

	switch {
	case first:
		// Only how it is now; what came before isn't known in full.
		if running && !timed {
			add(started, history.Started, "")
		} else if st.ActiveState == "failed" {
			add(stop.At, history.Failed, reason(stop))
		}
		p.Failed = st.ActiveState == "failed"
	case timed:
		// It runs over and over, so only failures are news.
		if failed {
			add(stop.At, history.Failed, reason(stop))
		} else if fresh && p.Failed {
			add(stop.At, history.Recovered, "ran without an error")
		}
		if fresh {
			p.Failed = failed
		}
	case running && !newRun: // e.g. it reloaded its settings
	default:
		r.changed(s, p, st, stop, fresh, failed, newRun, started, add)
	}

	if fresh {
		p.Stopped = stop.At
	}
	if newRun || first {
		p.Started = started
	}
	p.Running, p.Waiting, p.Restarts = running, restarting, st.NRestarts
	return events
}

// changed records that a run ended, that one began, or both.
func (r *recorder) changed(s config.Service, p *seen, st systemd.Status, stop systemd.Stop, fresh, failed, newRun bool, started time.Time,
	add func(time.Time, history.Kind, string)) {
	begin := func(detail string) {
		if newRun && !p.Looping {
			add(started, history.Started, detail)
		}
	}
	const bySystemd = "by systemd, after it failed"
	rebooted := newRun && !p.Started.IsZero() && p.Started.Before(r.boot) && started.After(r.boot)
	switch {
	case failed:
		if d := stop.RanFor(); d < quickFail { // also when it's unknown
			p.Quick++
		} else {
			p.Quick = 1
		}
		final := st.ActiveState == "failed"
		switch {
		case p.Looping && !final:
		case p.Quick >= maxQuickFails && !final:
			p.Looping = true
			add(stop.At, history.Failed, "keeps failing: "+reason(stop))
		default:
			p.Looping = false
			add(stop.At, history.Failed, reason(stop))
		}
		p.Failed = true
		if st.NRestarts > 0 {
			begin(bySystemd)
		} else {
			begin("")
		}
		return
	case !fresh && newRun && !p.Running && p.Failed && st.NRestarts > 0:
		begin(bySystemd) // the failure has been recorded; more may follow
		return
	case rebooted:
		p.Looping = false
		begin("after the computer restarted")
	case fresh && newRun && (stop.Restart || started.Sub(stop.At) < 3*time.Second):
		p.Looping = false
		if !r.deployed(s, started) {
			add(started, history.Restarted, "")
		}
	case !fresh && newRun && p.Running:
		// The journal doesn't tell how it ended: this user can't read it, or
		// it's gone.
		switch {
		case st.NRestarts > p.Restarts:
			add(started, history.Restarted, "by systemd, after it ended")
		case !r.deployed(s, started):
			add(started, history.Restarted, "")
		}
	default:
		if fresh {
			p.Looping = false
			why := stop.Cause()
			if stop.Asked && stop.Result == "" {
				why = "on request"
			}
			add(stop.At, history.Stopped, why)
		} else if !newRun && p.Waiting {
			p.Looping = false
			add(st.Changed, history.Stopped, "on request, before systemd started it again")
		} else if !newRun && p.Running {
			p.Looping = false
			add(st.Changed, history.Stopped, "")
		}
		begin("")
	}
	p.Quick, p.Failed = 0, false
}

// reason is why a run failed, with the program's last words.
func reason(s systemd.Stop) string {
	out := s.Cause()
	if s.FailedToRun() && s.Detail != "" {
		out = strings.TrimSuffix(s.Detail, ".")
	}
	if l := []rune(strings.TrimSpace(s.LastLine)); len(l) > 0 {
		if len(l) > 200 {
			l = append(l[:200], '…')
		}
		out += " — " + string(l)
	}
	if s.GaveUp {
		out += " (systemd gave up restarting it)"
	}
	return out
}

// ------------------------------------------------------------------ deploys

// recordDeploys is restart, and writes down each new binary and what became
// of it.
func (r *recorder) recordDeploys(restart watcher.Restarter) watcher.Restarter {
	return func(t watcher.Target, ctime time.Time) (result, detail string) {
		if t.Self {
			return restart(t, ctime)
		}
		set := func(to time.Time) {
			r.mu.Lock()
			r.deploys[t.Key] = span{ctime, to}
			r.mu.Unlock()
		}
		set(time.Time{})
		result, detail = restart(t, ctime)
		set(time.Now())
		e := history.Event{At: ctime, Unit: t.Unit, Scope: t.Scope, Kind: history.Deployed, Detail: detail}
		switch {
		case result == "failed" || result == "error":
			e.Kind = history.DeployFailed
		case detail == "":
			e.Detail = "restarted with the new binary"
		}
		r.write([]history.Event{e})
		return result, detail
	}
}

// deployed reports whether a run that began then is part of a deploy.
func (r *recorder) deployed(s config.Service, started time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.deploys[s.Key()]
	return ok && !started.Before(d.from.Add(-time.Second)) && (d.to.IsZero() || !started.After(d.to))
}

// ------------------------------------------------------------------ health

func (r *recorder) healthDue(s config.Service, st systemd.Status, now time.Time) bool {
	p := r.seen[s.Key()]
	if s.URL == "" || st.ActiveState != "active" || (p.Down.IsZero() && now.Sub(st.Since) < settle) {
		p.bad = 0 // not running is no outage of its own
		return false
	}
	return !now.Before(p.next)
}

// answered takes the answer to a health check. An outage counts from the
// second check in a row that fails.
func (r *recorder) answered(s config.Service, a health.Result, now time.Time) []history.Event {
	p := r.seen[s.Key()]
	e := history.Event{At: now, Unit: s.Unit, Scope: s.Scope}
	if !a.Down() {
		p.bad, p.next = 0, now.Add(healthEvery)
		if a.Note != "" || p.Down.IsZero() {
			return nil
		}
		e.Kind, e.Detail = history.Up, "after "+now.Sub(p.Down).Truncate(time.Second).String()
		p.Down = time.Time{}
		return []history.Event{e}
	}
	p.next = now
	if p.bad++; p.bad == 1 {
		p.badSince = now
	}
	if p.bad < 2 || !p.Down.IsZero() {
		return nil
	}
	p.Down = p.badSince
	e.At, e.Kind, e.Detail = p.badSince, history.Down, a.Problem()
	return []history.Event{e}
}
