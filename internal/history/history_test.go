package history

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"serviceman/internal/config"
)

func TestAppendLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "history.jsonl")
	if ev, err := Load(path); ev != nil || err != nil {
		t.Errorf("no file: %v, %v", ev, err)
	}
	at := time.Now().Round(0)
	e := Event{At: at, Unit: "web.service", Scope: config.User, Kind: Failed, Detail: `exited with status 1: "a" <b>`}
	if err := Append(path, e, Event{At: at.Add(time.Second), Unit: "web.service", Scope: config.User, Kind: Started}); err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("{\"at\":\"20\n")
	f.Close()
	Append(path, Event{At: at.Add(time.Minute), Unit: "db.service", Scope: config.System, Kind: Up})
	ev, err := Load(path)
	if err != nil || len(ev) != 3 || !ev[0].At.Equal(at) || ev[0].Detail != e.Detail || ev[2].Kind != Up || ev[2].Key() != "system/db.service" {
		t.Errorf("%+v, %v", ev, err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
}

// A full file loses its older half, and stays readable and private.
func TestTrim(t *testing.T) {
	defer func(n int64) { maxSize = n }(maxSize)
	maxSize = 4000
	path := filepath.Join(t.TempDir(), "history.jsonl")
	for i := range 200 {
		if err := Append(path, Event{At: time.Now(), Unit: fmt.Sprintf("n%d.service", i), Scope: config.User, Kind: Started}); err != nil {
			t.Fatal(err)
		}
	}
	ev, err := Load(path)
	if err != nil || len(ev) < 15 || len(ev) > 50 || ev[len(ev)-1].Unit != "n199.service" {
		t.Fatalf("%d events, %v", len(ev), err)
	}
	for i, e := range ev {
		if want := fmt.Sprintf("n%d.service", 200-len(ev)+i); e.Unit != want {
			t.Fatalf("event %d is %s, want %s", i, e.Unit, want)
		}
	}
	if fi, _ := os.Stat(path); fi.Size() > maxSize || fi.Mode().Perm() != 0o600 {
		t.Errorf("%d bytes, mode %v", fi.Size(), fi.Mode())
	}
}
