package health

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"serviceman/internal/config"
	"serviceman/internal/whodis"
)

func TestCheckAll(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/broken" {
			w.WriteHeader(502)
		}
	}))
	defer srv.Close()
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(300 * time.Millisecond) }))
	defer hang.Close()
	defer func(d time.Duration) { timeout = d }(timeout)
	timeout = 100 * time.Millisecond
	gone := httptest.NewServer(nil)
	gone.Close()
	svc := func(name, url string) config.Service {
		return config.Service{Unit: name, Scope: config.User, URL: url}
	}
	svcs := []config.Service{svc("ok", srv.URL), svc("broken", srv.URL+"/broken"), svc("gone", gone.URL),
		svc("none", ""), svc("unknown", config.AutoURL), svc("silent", config.AutoURL), svc("hangs", hang.URL)}
	res := CheckAll(svcs, func(s config.Service) string {
		if s.Unit == "silent" {
			return "/nonexistent"
		}
		return ""
	}, &whodis.Cache{})
	if len(res) != 5 {
		t.Errorf("%d results, want 5: %+v", len(res), res)
	}
	if r := res[svcs[0].Key()]; r.Down() || r.Code != 200 || r.URL != srv.URL {
		t.Errorf("ok: %+v", r)
	}
	if r := res[svcs[1].Key()]; !r.Down() || r.Code != 502 {
		t.Errorf("broken: %+v", r)
	}
	if r := res[svcs[2].Key()]; !r.Down() || r.Err == nil {
		t.Errorf("gone: %+v", r)
	}
	for i, want := range map[int]string{1: "answered 502 Bad Gateway", 2: "connection refused", 6: "no answer in 100ms"} {
		if got := res[svcs[i].Key()].Problem(); got != want {
			t.Errorf("%s: %q, want %q", svcs[i].Unit, got, want)
		}
	}
	if r := res[svcs[5].Key()]; r.Down() || r.Note != "no info" {
		t.Errorf("silent: %+v", r)
	}
}
