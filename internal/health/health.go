// Package health checks whether services answer at their health-check URL.
package health

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"serviceman/internal/config"
	"serviceman/internal/whodis"
)

// timeout is how long a service has to answer.
var timeout = 4 * time.Second

// Result is a service's answer.
type Result struct {
	Code int
	Dur  time.Duration
	Err  error
	URL  string // the one asked
	// Note replaces the check for an "auto" URL that has nothing to check
	// yet: "no port" (the server hasn't picked one) or "no info" (its binary
	// doesn't answer whodis).
	Note string
}

// Down reports whether the service doesn't answer, or says it's broken.
func (r Result) Down() bool { return r.Err != nil || r.Code >= 500 }

// Check asks a service. binary is its executable, which knows an "auto" URL;
// ok is false when it's needed and unknown (""), or when there is no URL.
func Check(s config.Service, binary string, cache *whodis.Cache) (r Result, ok bool) {
	r.URL = s.URL
	switch {
	case s.URL == "":
		return r, false
	case s.URL == config.AutoURL:
		if binary == "" {
			return r, false
		}
		r.URL = ""
		if info, err := cache.Query(binary); err != nil {
			r.Note = "no info"
		} else if r.URL = info.HealthURL(); r.URL == "" {
			r.Note = "no port"
		}
		if r.Note != "" {
			return r, true
		}
	}
	client := &http.Client{Timeout: timeout}
	start := time.Now()
	resp, err := client.Get(r.URL)
	r.Dur = time.Since(start)
	if err != nil {
		r.Err = err
		return r, true
	}
	r.Code = resp.StatusCode
	resp.Body.Close()
	return r, true
}

// CheckAll checks several services at the same time; the results are by
// config.Service.Key, without the ones that can't be checked.
func CheckAll(svcs []config.Service, binary func(config.Service) string, cache *whodis.Cache) map[string]Result {
	res := map[string]Result{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, s := range svcs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r, ok := Check(s, binary(s), cache); ok {
				mu.Lock()
				res[s.Key()] = r
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return res
}

// Problem says what's wrong with a service that's Down.
func (r Result) Problem() string {
	var ue *url.Error
	switch {
	case r.Err == nil:
		return strings.TrimSpace(fmt.Sprintf("answered %d %s", r.Code, http.StatusText(r.Code)))
	case os.IsTimeout(r.Err):
		return "no answer in " + timeout.String()
	case errors.Is(r.Err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.As(r.Err, &ue):
		return ue.Err.Error()
	}
	return r.Err.Error()
}
