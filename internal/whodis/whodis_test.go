package whodis

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const answer = `{"whodis": 1, "name": "app", "description": "An app", "args": ["serve"],
"port": 10003, "health_path": "/health", "config_path": "~/.config/app/config.json",
"port_file": "~/.local/state/app/port", "data_dir": "/srv/services/app", "env_file": null,
"proxy": {"https": true, "password": true, "redirect_root": "/web/"}, "later": {"a": 1}}`

// script writes an executable shell script and returns its path.
func script(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "app")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestQuery(t *testing.T) {
	i, err := Query(script(t, "[ \"$*\" = whodis ] && cat <<'J'\n"+answer+"\nJ\n"))
	if err != nil {
		t.Fatal(err)
	}
	if i.Description != "An app" || i.Port != 10003 || i.DataDir != (Path{Value: "/srv/services/app"}) || i.EnvFile != (Path{}) {
		t.Errorf("info = %+v", i)
	}
	if u := i.HealthURL(); u != "http://127.0.0.1:10003/health" {
		t.Errorf("HealthURL = %q", u)
	}
}

// "pending" is neither a value nor none.
func TestPending(t *testing.T) {
	i, err := Parse([]byte(`{"whodis": 1, "port": "pending", "health_path": "/health", "data_dir": "pending", "env_file": null}`))
	if err != nil || i.Port != 0 || i.HealthURL() != "" || i.DataDir != (Path{Pending: true}) || i.EnvFile != (Path{}) {
		t.Errorf("info = %+v, %v", i, err)
	}
	if i, err := Parse([]byte(`{"whodis": 1, "port": null}`)); err != nil || i.Port != 0 {
		t.Errorf("null port: %+v, %v", i, err)
	}
}

// The arguments reach the server as they are: systemd's specifiers,
// variables, separators and quotes are escaped.
func TestExecStart(t *testing.T) {
	i := Info{Args: []string{"serve", "--dir", "/my files", `a"b\c`, "100%", "$HOME", ";", ""}}
	want := `/opt/app serve --dir "/my files" "a\"b\\c" 100%% $$HOME ";" ""`
	if e := i.ExecStart("/opt/app"); e != want {
		t.Errorf("ExecStart = %s, want %s", e, want)
	}
}

// Answers that can't be used are no answer: other output, no version, or a
// major version not known here, even one whose keys look the same.
func TestParseRejects(t *testing.T) {
	for _, s := range []string{
		"", "hello", "null", "[]", answer + answer, `{"name": "app"}`, `{"whodis": 0}`, `{"whodis": "1"}`,
		strings.Replace(answer, `"whodis": 1`, `"whodis": 2`, 1),
		strings.Replace(answer, "10003", "0", 1), strings.Replace(answer, "10003", "70000", 1), strings.Replace(answer, "10003", `"auto"`, 1),
	} {
		if i, err := Parse([]byte(s)); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: %+v, %v", s, i, err)
		}
	}
	if _, err := Parse([]byte(`{"whodis": 2, "port": {}}`)); err == nil || !strings.Contains(err.Error(), "version 2") {
		t.Errorf("another version isn't named: %v", err)
	}
}

// A program that never mentions whodis is not run at all, nor is one that only contains look-alikes: other
// command names and their JSON keys, or the MIME type every Bun or Node binary carries.
func TestUnrelatedBinaryIsNotRun(t *testing.T) {
	for _, body := range []string{
		"",
		"# service-info service_info\n",
		"# server-info server_info proxy-info proxy_info\n",
		"# application/vnd.3gpp-v2x-local-service-information\n",
	} {
		ran := filepath.Join(t.TempDir(), "ran")
		bin := script(t, body+"touch "+ran+"\n")
		if _, err := Query(bin); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%q: err = %v, want ErrUnsupported", body, err)
		}
		if _, err := os.Stat(ran); err == nil {
			t.Errorf("%q: the binary was run", body)
		}
	}
}

// One that mentions it but fails or prints something else has no answer.
func TestFailingOrBadAnswer(t *testing.T) {
	for _, body := range []string{"# whodis\nexit 2\n", "# whodis\necho hello\n", "echo '" + answer + "' # whodis\nexit 1\n"} {
		if _, err := Query(script(t, body)); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%q: err = %v, want ErrUnsupported", body, err)
		}
	}
}

// No answer in time is a temporary failure: it isn't remembered. Children
// that keep stdout open don't hold it up either.
func TestTimeout(t *testing.T) {
	bin := script(t, "# whodis\nsleep 20\n")
	var c Cache
	start := time.Now()
	_, err := c.Query(bin)
	if err == nil || errors.Is(err, ErrUnsupported) {
		t.Errorf("err = %v, want a timeout", err)
	}
	if d := time.Since(start); d > Timeout+2*time.Second {
		t.Errorf("gave up after %s", d)
	}
	if _, ok := c.Peek(bin); ok {
		t.Error("the timeout was remembered")
	}
}

// The marker is found across the boundary between two read chunks.
func TestSupportsAcrossChunks(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big")
	data := make([]byte, 1<<20+20)
	copy(data[1<<20-5:], "whodis")
	os.WriteFile(p, data, 0o755)
	if !Supports(p) {
		t.Error("marker split across chunks not found")
	}
	os.WriteFile(p, make([]byte, 3<<20), 0o755)
	if Supports(p) || Supports(filepath.Join(t.TempDir(), "missing")) {
		t.Error("found a marker that isn't there")
	}
}

// The cache runs a binary once, and again when the binary, its config file or its port file changes.
func TestCache(t *testing.T) {
	dir := t.TempDir()
	cfg, port, count := filepath.Join(dir, "config.json"), filepath.Join(dir, "port"), filepath.Join(dir, "count")
	bin := script(t, `echo x >> `+count+`
[ "$1" = whodis ] && echo '{"whodis": 1, "config_path": "`+cfg+`", "port_file": "`+port+`"}'
`)
	runs := func() int { b, _ := os.ReadFile(count); return strings.Count(string(b), "x") }
	settle := func() { time.Sleep(2 * clockSlack) } // a file just written makes the next answer provisional
	var c Cache
	if _, ok := c.Peek(bin); ok {
		t.Error("Peek knows a binary never asked")
	}
	for range 3 {
		if i, err := c.Query(bin); err != nil || i.ConfigPath != cfg {
			t.Fatalf("Query = %+v, %v", i, err)
		}
	}
	if i, ok := c.Peek(bin); !ok || i == nil || runs() != 1 {
		t.Errorf("Peek = %v, %v after %d runs, want the answer after 1", i, ok, runs())
	}
	// The server's first start writes its port: ask again.
	os.WriteFile(port, []byte("10000\n"), 0o644)
	if _, ok := c.Peek(bin); ok {
		t.Error("Peek still holds after the port file appeared")
	}
	settle()
	c.Query(bin)
	c.Query(bin)
	if runs() != 2 {
		t.Errorf("%d runs, want 2", runs())
	}
	// The config was replaced (data_dir may have changed).
	os.WriteFile(cfg, []byte("{}"), 0o644)
	settle()
	c.Query(bin)
	if runs() != 3 {
		t.Errorf("%d runs, want 3", runs())
	}
	// Redeployed.
	os.WriteFile(bin, append(must(os.ReadFile(bin)), '\n'), 0o755)
	c.Query(bin)
	if runs() != 4 {
		t.Errorf("%d runs, want 4", runs())
	}
	// An unrelated binary isn't run, and that is remembered too.
	other := script(t, "exit 0\n")
	if _, err := c.Query(other); !errors.Is(err, ErrUnsupported) {
		t.Errorf("err = %v", err)
	}
	if i, ok := c.Peek(other); !ok || i != nil {
		t.Errorf("Peek(other) = %v, %v; want known unsupported", i, ok)
	}
	var nilCache *Cache
	if _, err := nilCache.Query(bin); err != nil {
		t.Errorf("nil cache: %v", err)
	}
}

// A port written while the server is being asked, after it read the missing port file, isn't missed: the
// answer already has the port file's new time, but is older than the file.
func TestCachePortPickedWhileAsking(t *testing.T) {
	port := filepath.Join(t.TempDir(), "port")
	bin := script(t, `# whodis
p='"pending"'; [ -s `+port+` ] && p=$(cat `+port+`)
echo "{\"whodis\": 1, \"port\": $p, \"port_file\": \"`+port+`\"}"
[ -s `+port+` ] || echo 10000 > `+port+`
`)
	var c Cache
	if i, err := c.Query(bin); err != nil || i.Port != 0 {
		t.Fatalf("first answer = %+v, %v; want a pending port", i, err)
	}
	if i, ok := c.Peek(bin); !ok || i == nil {
		t.Error("Peek doesn't know the provisional answer")
	}
	if i, err := c.Query(bin); err != nil || i.Port != 10000 {
		t.Errorf("second answer = %+v, %v; want port 10000", i, err)
	}
}

// A server that can't answer because of its config file is asked again after a while: without an answer,
// there's no file to watch.
func TestCacheRetriesUnusable(t *testing.T) {
	defer func(d time.Duration) { retryAfter = d }(retryAfter)
	cfg := filepath.Join(t.TempDir(), "config.json")
	bin := script(t, `# whodis
[ -s `+cfg+` ] || exit 1
echo '{"whodis": 1, "port": 10000, "config_path": "`+cfg+`"}'
`)
	var c Cache
	retryAfter = time.Hour
	if _, err := c.Query(bin); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
	os.WriteFile(cfg, []byte("{}"), 0o644) // repaired
	if _, err := c.Query(bin); !errors.Is(err, ErrUnsupported) {
		t.Errorf("asked again before retryAfter: %v", err)
	}
	retryAfter = 0
	if i, err := c.Query(bin); err != nil || i.Port != 10000 {
		t.Errorf("after the repair = %+v, %v; want port 10000", i, err)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
