// Package classify compares test results between two versions of go-toml.
package classify

import (
	"regexp"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/crater/internal/runner"
)

// Class is the category of a test, or of a package that did not run normally.
type Class string

// Classes.
const (
	Pass          Class = "pass"
	Skipped       Class = "skipped"
	Regression    Class = "regression"
	Fixed         Class = "fixed"
	Flaky         Class = "flaky"
	AlreadyBroken Class = "already broken"
	BuildFailure  Class = "build failure"
	Environment   Class = "environment failure"
	Timeout       Class = "timeout"
)

// Classes lists every class, most important first.
var Classes = []Class{
	Regression, Flaky, Fixed, AlreadyBroken, BuildFailure, Environment, Timeout, Skipped, Pass,
}

// Finding is the classification of one test. Test is empty when it is about
// the package as a whole.
type Finding struct {
	Package string `json:"package"`
	Test    string `json:"test,omitempty"`
	Class   Class  `json:"class"`
	// Detail says what is not obvious from the class.
	Detail    string          `json:"detail,omitempty"`
	Baseline  []runner.Status `json:"baseline"`
	Candidate []runner.Status `json:"candidate"`
	Output    string          `json:"output,omitempty"`
}

// missing is the status of a test that a run did not report.
const missing runner.Status = "missing"

var environmentRE = regexp.MustCompile(`(?i)dial (tcp|udp|unix)|no such host|connection refused|network is unreachable|` +
	`temporary failure in name resolution|could not resolve host|executable file not found|` +
	`(open|stat|lstat|chdir|read) \S+: no such file or directory|file does not exist|docker not found|` +
	`signal: killed|permission denied|read-only file system|no space left on device|GOPROXY=off|unknown userid`)

// NeedsRerun returns the packages in which candidate differs from the
// baseline, and which must run again to tell a regression from a flake.
func NeedsRerun(baseline []*runner.Run, candidate *runner.Run) []string {
	var out []string
	for name := range baseline[0].Packages {
		for _, f := range compare(name, baseline, []*runner.Run{candidate}) {
			if f.Class == Regression || f.Class == Fixed {
				out = append(out, name)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// Compare classifies every test of every package. The first candidate run
// covers all packages; later ones may cover only some of them.
func Compare(baseline, candidate []*runner.Run) []Finding {
	var names []string
	for name := range baseline[0].Packages {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []Finding
	for _, name := range names {
		out = append(out, compare(name, baseline, candidate)...)
	}
	return out
}

func packages(name string, runs []*runner.Run) []*runner.Package {
	var out []*runner.Package
	for _, r := range runs {
		if p := r.Packages[name]; p != nil {
			out = append(out, p)
		}
	}
	return out
}

func compare(name string, baseline, candidate []*runner.Run) []Finding {
	base, cand := packages(name, baseline), packages(name, candidate)

	pkg := Finding{Package: name}
	for _, p := range base {
		pkg.Baseline = append(pkg.Baseline, p.Status)
	}
	for _, p := range cand {
		pkg.Candidate = append(pkg.Candidate, p.Status)
	}
	pkg.Class = classify(pkg.Baseline, pkg.Candidate)
	pkg.Output = failure(base, cand, pkg.Class, "")
	refine(&pkg)

	tests := map[string]bool{}
	for _, p := range append(append([]*runner.Package{}, base...), cand...) {
		for t := range p.Tests {
			tests[t] = true
		}
	}
	names := make([]string, 0, len(tests))
	for t := range tests {
		names = append(names, t)
	}
	sort.Strings(names)

	byName := map[string]*Finding{}
	var found []*Finding
	for _, t := range names {
		f := &Finding{Package: name, Test: t, Baseline: statuses(base, t), Candidate: statuses(cand, t)}
		if !classifyTest(f, base, cand) {
			continue
		}
		f.Output = failure(base, cand, f.Class, t)
		refine(f)
		byName[t] = f
		found = append(found, f)
	}

	// A parent test fails because its subtest does. Report the subtest only.
	covered := map[string]bool{}
	for _, f := range found {
		for t := f.Test; f.Class != Pass && f.Class != Skipped; {
			i := strings.LastIndexByte(t, '/')
			if i < 0 {
				break
			}
			t = t[:i]
			if parent := byName[t]; parent != nil && family(parent.Class) == family(f.Class) {
				covered[t] = true
			}
		}
	}
	out := make([]Finding, 0, len(found)+1)
	explained := false
	for _, f := range found {
		if covered[f.Test] {
			continue
		}
		explained = explained || family(f.Class) == family(pkg.Class)
		out = append(out, *f)
	}
	// Likewise, a package result matters only if no test accounts for it.
	if pkg.Class != Pass && pkg.Class != Skipped && !explained {
		out = append(out, pkg)
	}
	return out
}

func statuses(pkgs []*runner.Package, test string) []runner.Status {
	out := make([]runner.Status, 0, len(pkgs))
	for _, p := range pkgs {
		s := missing
		if r, ok := p.Tests[test]; ok {
			s = r.Status
		}
		out = append(out, s)
	}
	return out
}

// reached reports whether a run got far enough to execute a test, had the test
// existed: its package ran to completion and no parent test failed.
func reached(p *runner.Package, test string) bool {
	if p.Status == runner.BuildFail || p.Status == runner.Timeout || strings.Contains(p.Output, "panic: ") {
		return false
	}
	for t, r := range p.Tests {
		if r.Status != runner.Pass && r.Status != runner.Skip {
			if strings.HasPrefix(test, t+"/") || strings.Contains(r.Output, "\npanic: ") || strings.HasPrefix(r.Output, "panic: ") {
				return false
			}
		}
	}
	return true
}

// classifyTest sets the class of f. It returns false if the test did not run
// for a reason that is reported elsewhere.
func classifyTest(f *Finding, base, cand []*runner.Package) bool {
	drop := func(pkgs []*runner.Package, s []runner.Status) []runner.Status {
		var out []runner.Status
		for i, p := range pkgs {
			if s[i] != missing || reached(p, f.Test) {
				out = append(out, s[i])
			}
		}
		return out
	}
	b, c := drop(base, f.Baseline), drop(cand, f.Candidate)
	if len(b) == 0 || len(c) == 0 {
		return false
	}
	// Tests can have generated names, which differ in every run.
	present := 0
	for _, s := range b {
		if s != missing {
			present++
		}
	}
	if present < len(b) {
		return false
	}
	f.Class = classify(b, c)
	if len(b) < len(base) && (f.Class == Regression || f.Class == Fixed) {
		// Something else in the package is flaky, so this is not solid enough.
		f.Class = Flaky
	}
	if f.Class == Regression && c[0] == missing {
		f.Detail = "the test no longer runs"
		if renamed(f.Test, base, cand[0]) {
			f.Class, f.Detail = Pass, "the subtest has another name on the candidate, and its parent passes"
		}
	}
	if len(b) != len(base) || len(c) != len(cand) {
		f.Detail = strings.TrimPrefix(f.Detail+"; not every run reached this test", "; ")
	}
	return true
}

// family groups the classes that differ only in the reason of the failure.
func family(c Class) Class {
	if c == Environment {
		return AlreadyBroken
	}
	return c
}

// renamed reports whether a missing subtest was replaced by one that never
// existed in the baseline, under a parent that still passes.
func renamed(test string, base []*runner.Package, cand *runner.Package) bool {
	i := strings.LastIndexByte(test, '/')
	if i < 0 || cand.Tests[test[:i]].Status != runner.Pass {
		return false
	}
next:
	for t := range cand.Tests {
		if !strings.HasPrefix(t, test[:i+1]) {
			continue
		}
		for _, p := range base {
			if _, ok := p.Tests[t]; ok {
				continue next
			}
		}
		return true
	}
	return false
}

func good(s runner.Status) bool { return s == runner.Pass || s == runner.Skip }

func count(ss []runner.Status) (ok, bad int) {
	for _, s := range ss {
		if good(s) {
			ok++
		} else {
			bad++
		}
	}
	return ok, bad
}

func classify(base, cand []runner.Status) Class {
	bOK, bBad := count(base)
	cOK, cBad := count(cand)
	switch {
	case bOK > 0 && bBad > 0, cOK > 0 && cBad > 0:
		return Flaky
	case bBad == 0 && cBad > 0:
		return Regression
	case bBad > 0 && cBad == 0:
		return Fixed
	case bBad > 0:
		switch base[0] {
		case runner.BuildFail:
			return BuildFailure
		case runner.Timeout:
			return Timeout
		default:
			return AlreadyBroken
		}
	}
	for _, s := range append(append([]runner.Status{}, base...), cand...) {
		if s == runner.Pass {
			return Pass
		}
	}
	return Skipped
}

func refine(f *Finding) {
	switch f.Class {
	case AlreadyBroken:
		if m := environmentRE.FindString(f.Output); m != "" {
			f.Class, f.Detail = Environment, "output contains \""+m+"\""
		}
	case Flaky:
		if _, bad := count(f.Baseline); bad == 0 {
			f.Detail = "only the candidate was inconsistent"
		}
	case Regression:
		switch f.Candidate[0] {
		case runner.BuildFail:
			f.Detail = "no longer builds"
		case runner.Timeout:
			f.Detail = "no longer finishes in time"
		default:
		}
	case Pass:
		if f.Baseline[0] == runner.Pass && f.Candidate[0] == runner.Skip {
			f.Detail = "skipped on the candidate"
		}
	default:
	}
}

// failure returns the output of the run that explains the class.
func failure(base, cand []*runner.Package, c Class, test string) string {
	order := append(append([]*runner.Package{}, cand...), base...)
	if c == Pass || c == Skipped {
		return ""
	}
	for _, p := range order {
		r := p.Result
		if test != "" {
			r = p.Tests[test]
		}
		if r.Status != "" && !good(r.Status) {
			return r.Output
		}
	}
	return ""
}
