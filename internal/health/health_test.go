package health

import (
	"net/http"
	"net/http/httptest"
	"testing"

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
	gone := httptest.NewServer(nil)
	gone.Close()
	svc := func(name, url string) config.Service {
		return config.Service{Unit: name, Scope: config.User, URL: url}
	}
	svcs := []config.Service{svc("ok", srv.URL), svc("broken", srv.URL+"/broken"), svc("gone", gone.URL),
		svc("none", ""), svc("unknown", config.AutoURL), svc("silent", config.AutoURL)}
	res := CheckAll(svcs, func(s config.Service) string {
		if s.Unit == "silent" {
			return "/nonexistent"
		}
		return ""
	}, &whodis.Cache{})
	if len(res) != 4 {
		t.Errorf("%d results, want 4: %+v", len(res), res)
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
	if r := res[svcs[5].Key()]; r.Down() || r.Note != "no info" {
		t.Errorf("silent: %+v", r)
	}
}
