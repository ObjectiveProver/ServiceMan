// Package history keeps what happened to the tracked services: the daemon
// writes it down, and the TUI shows it.
package history

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"serviceman/internal/config"
)

// Kind is what happened.
type Kind string

const (
	Started      Kind = "started"
	Stopped      Kind = "stopped" // on request, or it ended without an error
	Restarted    Kind = "restarted"
	Failed       Kind = "failed"
	Recovered    Kind = "recovered" // a timer's service ran without an error, after a run that failed
	Deployed     Kind = "deployed"  // its binary was replaced
	DeployFailed Kind = "deploy failed"
	Down         Kind = "down" // it stopped answering at its health-check URL
	Up           Kind = "up"   // it answers again
)

// Event is something that happened to a service.
type Event struct {
	At     time.Time    `json:"at"`
	Unit   string       `json:"unit"`
	Scope  config.Scope `json:"scope"`
	Kind   Kind         `json:"kind"`
	Detail string       `json:"detail,omitempty"`
}

// Key is the service's config.Service.Key.
func (e Event) Key() string { return config.Service{Unit: e.Unit, Scope: e.Scope}.Key() }

// maxSize is how big the file gets before its older half is dropped: about
// 8000 events.
var maxSize int64 = 1 << 20

// Append adds events to the file.
func Append(path string, events ...Event) error {
	if len(events) == 0 {
		return nil
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	for _, e := range events {
		if err := enc.Encode(e); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// Private, like the log files: what a service prints may be secret, and
	// the reason for a failure can hold some of it.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(b.Bytes()); err != nil {
		return err
	}
	if fi, err := f.Stat(); err == nil && fi.Size() > maxSize {
		return trim(path)
	}
	return nil
}

// trim drops the older half of the file.
func trim(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	b = b[len(b)/2:]
	if i := bytes.IndexByte(b, '\n'); i >= 0 {
		b = b[i+1:]
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Load reads the events, in the order they were written; without a file
// there are none.
func Load(path string) ([]Event, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var events []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Unit != "" { // not a line cut short by a crash
			events = append(events, e)
		}
	}
	return events, sc.Err()
}
