// Package whodis asks servers about themselves: `<binary> whodis` prints one
// JSON object with what a systemd unit and a health check need. It follows
// the "Rules for consumers" of the whodis contract, version 1.0
// (https://github.com/ObjectiveProver/whodis, CONTRACT.md).
package whodis

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"serviceman/internal/config"
)

// Command is the subcommand a server describes itself with. Only programs
// that contain it are run.
const Command = "whodis"

// major is the contract's major version known here, the answer's "whodis"
// key. Answers of another one may mean something else, so they aren't used.
const major = 1

// Timeout bounds how long a program may take to answer.
const Timeout = 3 * time.Second

// pending is the value of a key that isn't defined yet, such as the port of
// a server that picks it on its first start.
const pending = `"pending"`

// ErrUnsupported means a program has no whodis command, or gives an answer
// that can't be used.
var ErrUnsupported = errors.New("no usable " + Command + " answer")

// Info is what ServiceMan uses of an answer; other keys are ignored.
type Info struct {
	Description string   `json:"description"`
	Args        []string `json:"args"`
	Port        Port     `json:"port"`
	HealthPath  string   `json:"health_path"`
	// Paths may start with "~/". Servers are asked again when ConfigPath's or
	// PortFile's file changes.
	ConfigPath string `json:"config_path"`
	PortFile   string `json:"port_file"`
	DataDir    Path   `json:"data_dir"`
	EnvFile    Path   `json:"env_file"`
}

// Path is a path a server may not have (both fields zero) or not know yet.
type Path struct {
	Value   string
	Pending bool // there will be one, but it isn't defined yet
}

// UnmarshalJSON reads a path, null for none, or "pending".
func (p *Path) UnmarshalJSON(b []byte) error {
	*p = Path{Pending: string(b) == pending}
	if p.Pending {
		return nil
	}
	return json.Unmarshal(b, &p.Value)
}

// Port is a server's port on 127.0.0.1; 0 while it is pending.
type Port int

// UnmarshalJSON reads a port or "pending". null, which servers older than
// the contract give before their first start, means the same.
func (p *Port) UnmarshalJSON(b []byte) error {
	if s := string(b); s == pending || s == "null" {
		*p = 0
		return nil
	}
	n, err := strconv.Atoi(string(b))
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("port %s", b)
	}
	*p = Port(n)
	return nil
}

// Parse reads an answer. One that isn't a whodis answer, or is of a major
// version not known here, is ErrUnsupported.
func Parse(out []byte) (*Info, error) {
	// The version first: other keys may have another type in another version.
	var v struct {
		Whodis int `json:"whodis"`
	}
	if err := json.Unmarshal(out, &v); err != nil || v.Whodis < 1 {
		return nil, ErrUnsupported
	}
	if v.Whodis != major {
		return nil, fmt.Errorf("%w: it is version %d, only version %d is known", ErrUnsupported, v.Whodis, major)
	}
	var i Info
	if err := json.Unmarshal(out, &i); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	return &i, nil
}

// HealthURL is the health check on this machine ("" while the port is
// pending). It names 127.0.0.1, never localhost, which may resolve to ::1
// first while servers listen on 127.0.0.1 only.
func (i *Info) HealthURL() string {
	if i.Port == 0 {
		return ""
	}
	return fmt.Sprintf("http://127.0.0.1:%d/%s", i.Port, strings.TrimPrefix(i.HealthPath, "/"))
}

// ExecStart is the program followed by the server's arguments, written so
// that systemd passes each one exactly as it is.
func (i *Info) ExecStart(bin string) string {
	line := bin
	if strings.ContainsAny(bin, " \t\"'\\") {
		line = quote(bin)
	}
	for _, a := range i.Args {
		// "%" and "$" would start a specifier or a variable, also in quotes.
		a = strings.NewReplacer("%", "%%", "$", "$$").Replace(a)
		if a == "" || strings.ContainsAny(a, " \t\n\r\"'\\;") {
			a = quote(a)
		}
		line += " " + a
	}
	return line
}

// quote puts s in double quotes, as systemd reads them.
func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`).Replace(s) + `"`
}

// marker is what a binary that has the subcommand contains: the command's name. It has to be a rare word:
// every Bun or Node binary carries the MIME type "…-service-information", for instance. A binary that
// contains it by chance is run once, fails or prints something else, and is left alone.
var marker = []byte(Command)

// Query runs `bin whodis` and parses its answer. It returns ErrUnsupported for binaries without the
// subcommand.
func Query(bin string) (*Info, error) {
	if !Supports(bin) {
		return nil, ErrUnsupported
	}
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, Command)
	cmd.WaitDelay = 100 * time.Millisecond // don't wait for children that still hold stdout
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%s %s: no answer within %s", bin, Command, Timeout)
	}
	if err != nil {
		return nil, ErrUnsupported // e.g. "unknown command": the marker was a coincidence
	}
	return Parse(out)
}

// Supports tells whether bin looks like it has a `whodis` subcommand, by looking for its name in the file.
// Binaries without it are never run, so picking an unrelated program can't start it with an argument it
// doesn't know.
func Supports(bin string) bool {
	f, err := os.Open(bin)
	if err != nil {
		return false
	}
	defer f.Close()
	// Read in chunks, carrying the last len(marker)-1 bytes over so a marker split between two chunks
	// is still found.
	const chunk = 1 << 20
	keep := len(marker) - 1
	buf := make([]byte, keep+chunk)
	carry := 0
	for {
		n, err := io.ReadFull(f, buf[carry:])
		data := buf[:carry+n]
		if bytes.Contains(data, marker) {
			return true
		}
		if err != nil { // EOF or a short last read
			return false
		}
		carry = copy(buf, data[max(0, len(data)-keep):])
	}
}

////////////////////////////////////////////////////////////////////////////////
// Cache: remembered answers
////////////////////////////////////////////////////////////////////////////////

// Cache remembers binaries' answers, so lists drawn again and again run each binary once. An answer holds
// while the binary is unchanged (size and modification time) and while the server's config file and port
// file are: the port a server picks on its first start is written to the port file. A binary that didn't
// answer in time is asked again, and one without a usable answer after retryAfter. The zero value is ready to
// use; a nil Cache doesn't cache.
type Cache struct {
	mu sync.Mutex
	m  map[string]cached // by the binary's path, symlinks resolved
}

// retryAfter is how long "no usable answer" is remembered. A server whose config file can't be read gives none
// either, and doesn't say which file to watch for the repair.
var retryAfter = 30 * time.Second

// clockSlack covers file times being taken from a coarser clock than time.Now.
const clockSlack = 50 * time.Millisecond

// cached is one remembered answer and what it depends on.
type cached struct {
	size, mod int64    // the binary's size and mtime (ns)
	files     [2]int64 // the config and port files' mtimes (ns; 0 for a missing one)
	info      *Info
	err       error
	asked     time.Time
	// again: a file changed while the binary was asked, so the answer may be older than the file, e.g. than
	// a port just picked. Peek gives it, the next Query asks again.
	again bool
}

// Query is the package's Query with the answer remembered.
func (c *Cache) Query(bin string) (*Info, error) {
	if c == nil {
		return Query(bin)
	}
	path, fi, err := resolve(bin)
	if err != nil {
		return nil, ErrUnsupported
	}
	if e, ok := c.lookup(path, fi); ok && !e.again {
		return e.info, e.err
	}
	asked := time.Now()
	info, err := Query(bin)
	if err != nil && !errors.Is(err, ErrUnsupported) {
		return nil, err // no answer in time: ask again next time
	}
	e := cached{size: fi.Size(), mod: fi.ModTime().UnixNano(), info: info, err: err, asked: asked}
	if info != nil {
		e.files = filesMod(info)
		e.again = filesChangedSince(info, asked.Add(-clockSlack))
	}
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]cached{}
	}
	c.m[path] = e
	c.mu.Unlock()
	return info, err
}

// Peek is what the Cache already knows about bin, without running it (ok is false when it would have to).
func (c *Cache) Peek(bin string) (info *Info, ok bool) {
	if c == nil {
		return nil, false
	}
	path, fi, err := resolve(bin)
	if err != nil {
		return nil, false
	}
	e, ok := c.lookup(path, fi)
	return e.info, ok
}

// lookup is the remembered answer for path, if it still holds.
func (c *Cache) lookup(path string, fi os.FileInfo) (cached, bool) {
	c.mu.Lock()
	e, ok := c.m[path]
	c.mu.Unlock()
	if !ok || e.size != fi.Size() || e.mod != fi.ModTime().UnixNano() ||
		(e.info != nil && e.files != filesMod(e.info)) ||
		(e.info == nil && time.Since(e.asked) >= retryAfter) {
		return cached{}, false
	}
	return e, true
}

// resolve is bin's path with symlinks resolved, the cache's key, and that file's info.
func resolve(bin string) (string, os.FileInfo, error) {
	path, err := filepath.EvalSymlinks(bin)
	if err != nil {
		return "", nil, err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return "", nil, err
	}
	return path, fi, nil
}

// filesMod is the modification times of a server's config and port files (0 for one it doesn't name or
// that doesn't exist yet).
func filesMod(i *Info) (mod [2]int64) {
	for n, p := range []string{i.ConfigPath, i.PortFile} {
		if p == "" {
			continue
		}
		if fi, err := os.Stat(config.ExpandTilde(p)); err == nil {
			mod[n] = fi.ModTime().UnixNano()
		}
	}
	return mod
}

// filesChangedSince tells whether a server's config or port file was written, or moved into place, after t.
func filesChangedSince(i *Info, t time.Time) bool {
	for _, p := range []string{i.ConfigPath, i.PortFile} {
		if p == "" {
			continue
		}
		fi, err := os.Stat(config.ExpandTilde(p))
		if err != nil {
			continue
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && time.Unix(st.Ctim.Unix()).After(t) || fi.ModTime().After(t) {
			return true
		}
	}
	return false
}
