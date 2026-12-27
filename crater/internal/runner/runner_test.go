package runner

import (
	"reflect"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/crater/internal/manifest"
)

func TestParse(t *testing.T) {
	log := `{"Action":"build-output","ImportPath":"b","Output":"b.go:1:1: undefined: x\n"}
{"Action":"build-fail","ImportPath":"b"}
{"Action":"fail","Package":"b","FailedBuild":"b"}
not json
{"Action":"run","Package":"a","Test":"T"}
{"Action":"output","Package":"a","Test":"T","Output":"oops\n"}
{"Action":"fail","Package":"a","Test":"T"}
{"Action":"run","Package":"a","Test":"U"}
{"Action":"pass","Package":"a","Test":"U"}
{"Action":"fail","Package":"a"}
{"Action":"run","Package":"c","Test":"Slow"}
{"Action":"output","Package":"c","Test":"Slow","Output":"panic: test timed out after 4m0s\n"}
{"Action":"fail","Package":"c","Test":"Slow"}
{"Action":"fail","Package":"c"}
{"Action":"run","Package":"d","Test":"Killed"}
`
	got := parse(strings.NewReader(log), []string{"a", "b", "c", "d", "e"})
	want := map[string]Status{"a": Fail, "b": BuildFail, "c": Timeout, "d": Timeout, "e": Timeout}
	for name, s := range want {
		if got[name].Status != s {
			t.Errorf("%s: got %q, want %q", name, got[name].Status, s)
		}
	}
	if r := got["a"].Tests["T"]; r.Status != Fail || r.Output != "oops\n" {
		t.Errorf("a.T: got %+v", r)
	}
	if r := got["a"].Tests["U"]; r.Status != Pass {
		t.Errorf("a.U: got %+v", r)
	}
	if !strings.Contains(got["b"].Output, "undefined: x") {
		t.Errorf("b: missing compiler output, got %q", got["b"].Output)
	}
	for _, id := range [][2]string{{"c", "Slow"}, {"d", "Killed"}} {
		if s := got[id[0]].Tests[id[1]].Status; s != Timeout {
			t.Errorf("%v: got %q", id, s)
		}
	}
}

func TestSelectPackages(t *testing.T) {
	test := []string{"x_test.go"}
	all := []listed{
		{ImportPath: "m/config", Imports: []string{manifest.GoToml}, TestGoFiles: test},
		{ImportPath: "m/untested", Imports: []string{"m/config"}, Deps: []string{"m/config", manifest.GoToml}},
		{ImportPath: "m/app", Imports: []string{"m/untested"}, Deps: []string{"m/config", "m/untested"}, TestGoFiles: test},
		{ImportPath: "m/testonly", TestImports: []string{manifest.GoToml + "/unstable"}, TestGoFiles: test},
		{ImportPath: "m/usestestonly", Imports: []string{"m/testonly"}, Deps: []string{"m/testonly"}, TestGoFiles: test},
		{ImportPath: "m/viatest", XTestImports: []string{"m/untested"}, XTestGoFiles: test},
		{ImportPath: "m/other", TestGoFiles: test},
		// Uses go-toml, but only through a dependency of the module.
		{ImportPath: "m/viper", Imports: []string{"v"}, Deps: []string{"v", manifest.GoToml}, TestGoFiles: test},
	}
	want := []string{"m/app", "m/config", "m/testonly", "m/viatest"}
	if got := selectPackages(all); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestNormalize(t *testing.T) {
	r := &Run{Packages: map[string]*Package{"p": {Tests: map[string]Result{
		"T/{GET_/_0xc53e60}": {Status: Pass}, "T/{GET_/_0xc53e80}": {Status: Fail}, "T/0x1f": {Status: Pass},
	}}}}
	r.normalize()
	want := map[string]Result{"T/{GET_/_0xADDRESS}": {Status: Fail}, "T/0x1f": {Status: Pass}}
	if got := r.Packages["p"].Tests; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
