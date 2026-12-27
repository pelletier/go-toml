package classify

import (
	"testing"

	"github.com/pelletier/go-toml/crater/internal/runner"
)

type tests map[string]runner.Status

func run(status runner.Status, output string, ts tests) *runner.Run {
	p := &runner.Package{Result: runner.Result{Status: status, Output: output}, Tests: map[string]runner.Result{}}
	for name, s := range ts {
		p.Tests[name] = runner.Result{Status: s}
	}
	return &runner.Run{Packages: map[string]*runner.Package{"p": p}}
}

func ok(ts tests) *runner.Run  { return run(runner.Pass, "", ts) }
func bad(ts tests) *runner.Run { return run(runner.Fail, "", ts) }

func times(n int, r *runner.Run) []*runner.Run {
	var out []*runner.Run
	for range n {
		out = append(out, r)
	}
	return out
}

func TestCompare(t *testing.T) {
	pass, fail := ok(tests{"A": runner.Pass}), bad(tests{"A": runner.Fail})
	built := run(runner.BuildFail, "x.go:1:1: undefined", nil)
	hung := run(runner.Timeout, "", tests{"A": runner.Timeout})
	tcs := []struct {
		name      string
		base      []*runner.Run
		cand      []*runner.Run
		want      map[string]Class
		wantRerun bool
	}{
		{"pass", times(3, pass), times(1, pass), map[string]Class{"A": Pass}, false},
		{"regression", times(3, pass), times(4, fail), map[string]Class{"A": Regression}, true},
		{"candidate flake", times(3, pass), []*runner.Run{fail, pass, pass, pass}, map[string]Class{"A": Flaky}, true},
		{"fixed", times(3, fail), times(4, pass), map[string]Class{"A": Fixed}, true},
		{"baseline flake", []*runner.Run{pass, fail, pass}, times(1, fail), map[string]Class{"A": Flaky}, false},
		{"already broken", times(3, fail), times(1, fail), map[string]Class{"A": AlreadyBroken}, false},
		{"never built", times(3, built), times(1, built), map[string]Class{"": BuildFailure}, false},
		{"stops building", times(3, pass), times(4, built), map[string]Class{"": Regression}, true},
		{"always hangs", times(3, hung), times(1, hung), map[string]Class{"A": Timeout}, false},
		{"starts hanging", times(3, pass), times(4, hung), map[string]Class{"A": Regression}, true},
		{
			"subtest hides its parents",
			times(3, ok(tests{"A": runner.Pass, "A/b": runner.Pass, "A/b/c": runner.Pass, "A/d": runner.Pass})),
			times(4, bad(tests{"A": runner.Fail, "A/b": runner.Fail, "A/b/c": runner.Fail, "A/d": runner.Pass})),
			map[string]Class{"A/b/c": Regression, "A/d": Pass},
			true,
		},
		{
			"subtest not reached because its parent failed",
			times(3, ok(tests{"A": runner.Pass, "A/b": runner.Pass})),
			times(4, bad(tests{"A": runner.Fail})),
			map[string]Class{"A": Regression},
			true,
		},
		{
			"test disappears",
			times(3, ok(tests{"A": runner.Pass, "B": runner.Pass})),
			times(4, ok(tests{"B": runner.Pass})),
			map[string]Class{"A": Regression, "B": Pass},
			true,
		},
		{
			"generated names",
			[]*runner.Run{ok(tests{"B": runner.Pass, "A/1": runner.Pass}), ok(tests{"B": runner.Pass, "A/2": runner.Pass})},
			times(1, ok(tests{"B": runner.Pass, "A/3": runner.Pass})),
			map[string]Class{"B": Pass},
			false,
		},
		{
			"package fails without a failing test",
			times(3, pass),
			times(4, run(runner.Fail, "os.Exit", tests{"A": runner.Pass})),
			map[string]Class{"A": Pass, "": Regression},
			true,
		},
		{
			"panic stops the other tests",
			times(3, ok(tests{"A": runner.Pass, "B": runner.Pass})),
			times(4, run(runner.Fail, "panic: boom", tests{"A": runner.Fail})),
			map[string]Class{"A": Regression},
			true,
		},
		{
			"subtest renamed",
			times(3, ok(tests{"A": runner.Pass, "A/1": runner.Pass})),
			times(4, ok(tests{"A": runner.Pass, "A/2": runner.Pass})),
			map[string]Class{"A": Pass, "A/1": Pass},
			false,
		},
		{
			"baseline did not always reach the test",
			[]*runner.Run{ok(tests{"A": runner.Pass, "A/b": runner.Pass}), bad(tests{"A": runner.Fail}), bad(tests{"A": runner.Fail})},
			times(4, bad(tests{"A": runner.Fail, "A/b": runner.Fail})),
			map[string]Class{"A/b": Flaky},
			false,
		},
		{"skipped", times(3, ok(tests{"A": runner.Skip})), times(1, ok(tests{"A": runner.Skip})), map[string]Class{"A": Skipped}, false},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			got := map[string]Class{}
			for _, f := range Compare(tc.base, tc.cand) {
				got[f.Test] = f.Class
			}
			if len(got) != len(tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
			for k, c := range tc.want {
				if got[k] != c {
					t.Errorf("%q: got %q, want %q", k, got[k], c)
				}
			}
			if rerun := len(NeedsRerun(tc.base, tc.cand[0])) > 0; rerun != tc.wantRerun {
				t.Errorf("rerun: got %v, want %v", rerun, tc.wantRerun)
			}
		})
	}
}

func TestEnvironment(t *testing.T) {
	r := run(runner.Fail, "", nil)
	r.Packages["p"].Tests["A"] = runner.Result{Status: runner.Fail, Output: "dial tcp: lookup example.com: no such host"}
	fs := Compare(times(3, r), times(1, r))
	if len(fs) != 1 || fs[0].Class != Environment || fs[0].Detail == "" {
		t.Errorf("got %+v", fs)
	}
}
