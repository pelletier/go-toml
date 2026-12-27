package discover

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/crater/internal/manifest"
)

func TestRequirement(t *testing.T) {
	tcs := map[string]struct{ gomod, version, reason string }{
		"direct":     {"module m\nrequire github.com/pelletier/go-toml/v2 v2.2.0\n", "v2.2.0", ""},
		"indirect":   {"module m\nrequire (\n\tgithub.com/pelletier/go-toml/v2 v2.2.0 // indirect\n)\n", "", "only indirectly"},
		"v1":         {"module m\nrequire github.com/pelletier/go-toml v1.9.5\n", "", "does not require"},
		"unreleased": {"module m\nrequire github.com/pelletier/go-toml/v2 v2.4.4-0.20260718201843-686c980c4758\n", "", "newer than the baseline"},
		"renamed":    {"module other\nrequire github.com/pelletier/go-toml/v2 v2.2.0\n", "", "different path"},
	}
	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			v, reason := requirement([]byte(tc.gomod), "m", "v2.4.3")
			if v != tc.version || !strings.Contains(reason, tc.reason) || (reason == "") != (tc.reason == "") {
				t.Errorf("got %q, %q", v, reason)
			}
		})
	}
}

const sha = "0123456789012345678901234567890123456789"

func TestResolve(t *testing.T) {
	info := func(v, date string) string {
		return `{"Version":"` + v + `","Time":"` + date + `","Origin":{"Hash":"` + sha + `"}}`
	}
	need := "require github.com/pelletier/go-toml/v2 v2.2.0\n"
	pages := map[string]string{
		"/github.com/a/live/@v/master.info":  info("v1.0.0", "2020-01-01T00:00:00Z"),
		"/github.com/a/live/@v/dev.info":     info("v1.1.0", "2026-01-01T00:00:00Z"),
		"/github.com/a/live/@v/v1.1.0.mod":   "module github.com/a/live\n" + need,
		"/github.com/a/old/@v/main.info":     info("v1.0.0", "2020-01-01T00:00:00Z"),
		"/github.com/a/old/@v/v1.0.0.mod":    "module github.com/a/old\n" + need,
		"/github.com/a/old/v3/@latest":       info("v3.0.0", "2026-01-01T00:00:00Z"),
		"/github.com/a/mono/@v/main.info":    info("v1.0.0", "2026-01-01T00:00:00Z"),
		"/github.com/a/mono/@v/v1.0.0.mod":   "module github.com/a/mono\n",
		"/github.com/a/mono/x/@v/main.info":  info("v0.1.0", "2026-01-01T00:00:00Z"),
		"/github.com/a/mono/x/@v/v0.1.0.mod": "module github.com/a/mono/x\n" + need,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := pages[r.URL.Path]; ok {
			_, _ = w.Write([]byte(p))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	c := &client{http: srv.Client(), proxy: srv.URL + "/"}

	ps, ex := c.resolve(context.Background(), &repo{path: "github.com/a/live", packages: []string{"github.com/a/live/cfg"}}, nil, "v2.4.3")
	want := []manifest.Project{{Module: "github.com/a/live", Version: "v1.1.0", Commit: sha, Branch: "dev", Requires: "v2.2.0"}}
	if !reflect.DeepEqual(ps, want) || len(ex) != 0 {
		t.Errorf("live: got %+v, %+v", ps, ex)
	}
	ps, ex = c.resolve(context.Background(), &repo{path: "github.com/a/old", packages: []string{"github.com/a/old"}}, nil, "v2.4.3")
	if len(ps) != 0 || len(ex) != 1 || ex[0].Reason != "superseded by github.com/a/old/v3" {
		t.Errorf("old: got %+v, %+v", ps, ex)
	}
	ps, _ = c.resolve(context.Background(), &repo{path: "github.com/a/mono", packages: []string{"github.com/a/mono/x/cfg"}}, nil, "v2.4.3")
	if len(ps) != 1 || ps[0].Module != "github.com/a/mono/x" {
		t.Errorf("mono: got %+v", ps)
	}
	ps, ex = c.resolve(context.Background(), &repo{path: "github.com/a/gone", packages: []string{"github.com/a/gone"}}, nil, "v2.4.3")
	if len(ps) != 0 || len(ex) != 1 {
		t.Errorf("gone: got %+v, %+v", ps, ex)
	}
}

func TestProxyTimeoutsAreNotMistakenForMissingModules(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n++; n == 1 {
			http.Error(w, "not found: fetch timed out", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	b, err := (&client{http: srv.Client()}).get(context.Background(), srv.URL)
	if string(b) != "ok" || err != nil {
		t.Errorf("got %q, %v", b, err)
	}
}

func TestTruncatedAnswersAreRetried(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n++; n > 1 {
			_, _ = w.Write([]byte(`{"Version":"v1.0.0"}`))
		}
	}))
	defer srv.Close()
	v, err := (&client{http: srv.Client(), proxy: srv.URL + "/"}).info(context.Background(), "example.com/a", "latest")
	if err != nil || v.Version != "v1.0.0" {
		t.Errorf("got %v, %v", v, err)
	}
}

func TestParseImporters(t *testing.T) {
	page := `<a class="u-breakWord" href="/github.com/a/b/c">github.com/a/b/c</a><a href="/about">x</a>
<a class="u-breakWord" href="/github.com/pelletier/go-toml/v2/cmd/tomll">x</a><a class="u-breakWord" href="/example.org/x">x</a>`
	repos, unsupported := groupRepos(parseImporters([]byte(page)))
	if len(repos) != 1 || repos[0].path != "github.com/a/b" || !reflect.DeepEqual(unsupported, []string{"example.org/x"}) {
		t.Errorf("got %+v, %v", repos, unsupported)
	}
}
