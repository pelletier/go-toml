// Package triage explains regressions: which go-toml commit caused them, the
// smallest program that shows them, and who is at fault.
package triage

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/crater/internal/classify"
	"github.com/pelletier/go-toml/crater/internal/manifest"
	"github.com/pelletier/go-toml/crater/internal/runner"
)

// Verdict says who is at fault.
type Verdict string

// Verdicts. Unclear is the default: the others need evidence.
const (
	Bug     Verdict = "go-toml bug"
	Misuse  Verdict = "downstream misuse"
	Unclear Verdict = "unclear"
)

// Report explains the regressions of one project that share a cause.
type Report struct {
	Tests     []string `json:"tests"` // "package test"
	Commit    string   `json:"commit,omitempty"`
	Subject   string   `json:"subject,omitempty"`
	Steps     []string `json:"bisect,omitempty"`
	Verdict   Verdict  `json:"verdict"`
	Evidence  []string `json:"evidence"`
	Repro     *Repro   `json:"repro,omitempty"`
	NoRepro   string   `json:"no_repro,omitempty"` // why Repro is missing
	Calls     int      `json:"differing_calls"`
	SameCause bool     `json:"same_cause_assumed,omitempty"`
}

// Triager investigates regressions.
type Triager struct {
	Runner    *runner.Runner
	Baseline  runner.Toml
	Candidate runner.Toml
	Logf      func(string, ...any)
	// Program runs a program given as a tar and returns its output.
	Program func(ctx context.Context, tar []byte, args ...string) (string, error)
}

type step struct{ commit, subject string }

func (t *Triager) git(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", t.Runner.Repo}, args...)...).Output() //nolint:gosec // fixed commands
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return strings.TrimSpace(string(out)), nil
}

// history lists the commits after the baseline that change the library, oldest
// first.
func (t *Triager) history(ctx context.Context) ([]step, error) {
	if _, err := t.git(ctx, "merge-base", "--is-ancestor", t.Baseline.Commit, t.Candidate.Commit); err != nil {
		return nil, errors.New("the candidate is not based on the baseline release, so commits cannot be bisected")
	}
	out, err := t.git(ctx, "log", "--reverse", "--first-parent", "--format=%H %s", t.Baseline.Commit+".."+t.Candidate.Commit,
		"--", "*.go", "go.mod", ":!*_test.go", ":!cmd", ":!ossfuzz", ":!benchmark", ":!crater")
	if err != nil || out == "" {
		return nil, err
	}
	var steps []step
	for _, l := range strings.Split(out, "\n") {
		c, s, _ := strings.Cut(l, " ")
		steps = append(steps, step{c, s})
	}
	return steps, nil
}

// bisect returns the index of the first bad step, knowing that the last one is
// bad and that what comes before the first one is good.
func bisect(n int, bad func(int) (bool, error)) (int, error) {
	lo, hi := 0, n-1
	for lo < hi {
		mid := (lo + hi) / 2
		b, err := bad(mid)
		if err != nil {
			return 0, err
		}
		if b {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return hi, nil
}

func failed(r *runner.Run, f *classify.Finding) bool {
	p := r.Packages[f.Package]
	if p == nil {
		return true
	}
	s := p.Status
	if f.Test != "" {
		s = p.Tests[f.Test].Status
	}
	return s != runner.Pass && s != runner.Skip
}

func label(f *classify.Finding) string { return strings.TrimSpace(f.Package + " " + f.Test) }

// Project triages the regressions of one project.
func (t *Triager) Project(ctx context.Context, p *manifest.Project, regressions []classify.Finding) ([]*Report, error) {
	pkgs := map[string]bool{}
	for _, f := range regressions {
		pkgs[f.Package] = true
	}
	var names []string
	for n := range pkgs {
		names = append(names, n)
	}
	sort.Strings(names)

	steps, err := t.history(ctx)
	if err != nil || len(steps) == 0 {
		why := "no commit between the baseline and the candidate changes the library"
		if err != nil {
			why = err.Error()
		}
		rep := &Report{Verdict: Unclear, Evidence: []string{why}, NoRepro: "the commit at fault is not known"}
		for i := range regressions {
			rep.Tests = append(rep.Tests, label(&regressions[i]))
		}
		return []*Report{rep}, nil
	}

	// Runs are cached, so bisecting many tests costs no more than bisecting
	// one, as long as they share a cause.
	groups := map[int][]*classify.Finding{}
	for i := range regressions {
		f := &regressions[i]
		at, err := bisect(len(steps), func(i int) (bool, error) {
			r, err := t.Runner.Test(ctx, p, runner.Toml{Commit: steps[i].commit}, names, 1)
			if err != nil {
				return false, err
			}
			return failed(r, f), nil
		})
		if err != nil {
			return nil, err
		}
		groups[at] = append(groups[at], f)
	}
	var order []int
	for at := range groups {
		order = append(order, at)
	}
	sort.Ints(order)
	var out []*Report
	for _, at := range order {
		parent := t.Baseline.Commit
		if at > 0 {
			parent = steps[at-1].commit
		}
		t.Logf("triage    %s: %d regressions from %s %s", p.Module, len(groups[at]), steps[at].commit[:12], steps[at].subject)
		rep, err := t.explain(ctx, p, groups[at], parent, steps[at])
		if err != nil {
			return nil, err
		}
		out = append(out, rep)
	}
	return out, nil
}

func runPattern(test string) string {
	if test == "" {
		return ""
	}
	parts := strings.Split(test, "/")
	for i, p := range parts {
		parts[i] = "^" + strings.ReplaceAll(regexp.QuoteMeta(p), runner.AnyAddress, "0x[0-9a-f]+") + "$"
	}
	return strings.Join(parts, "/")
}

func (t *Triager) load(ctx context.Context, commit string) (lib files, volume string, err error) {
	b, err := t.Runner.Archive(ctx, commit)
	if err != nil {
		return nil, "", err
	}
	all, err := untar(b)
	if err != nil {
		return nil, "", err
	}
	tr, err := instrument(all)
	if err != nil {
		return nil, "", err
	}
	volume = "crater-trace-" + commit
	return library(all), volume, t.Runner.TarVolume(ctx, volume, tr.tar())
}

// maxCalls bounds the calls that are tried as a source for the repro.
const maxCalls = 5

func (t *Triager) explain(ctx context.Context, p *manifest.Project, fs []*classify.Finding, parent string, at step) (*Report, error) {
	rep := &Report{Commit: at.commit, Subject: at.subject, Verdict: Unclear, SameCause: len(fs) > 1}
	for _, f := range fs {
		rep.Tests = append(rep.Tests, label(f))
	}
	rep.Evidence = append(rep.Evidence, fmt.Sprintf("the tests pass with %s and fail with %s", parent[:12], at.commit[:12]))
	if fs[0].Candidate[0] == runner.BuildFail {
		rep.NoRepro = "the project no longer compiles; see the compiler output of the regression"
		return rep, nil
	}
	before, vb, err := t.load(ctx, parent)
	if err != nil {
		return nil, err
	}
	after, va, err := t.load(ctx, at.commit)
	if err != nil {
		return nil, err
	}
	var last error
	for _, f := range fs[:min(len(fs), maxCalls)] {
		var logs [2][]*record
		for i, v := range []string{vb, va} {
			b, err := t.Runner.Trace(ctx, p, v, f.Package, runPattern(f.Test))
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				last = err
				continue
			}
			logs[i] = parseTrace(b)
		}
		diff := differing(logs[0], logs[1])
		if rep.Calls = len(diff); len(diff) == 0 {
			if last == nil {
				last = errors.New("no Marshal, Unmarshal, Encode or Decode call of the test changed its result; it may use the unstable package directly")
			}
			continue
		}
		for _, r := range diff[:min(len(diff), maxCalls)] {
			var res *result
			var a *attempt
			rep.Repro, res, a, last = t.reproduce(ctx, r, before, after)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if last != nil {
				continue
			}
			var why []string
			rep.Verdict, why = judge(a, res)
			rep.Evidence = append(rep.Evidence, why...)
			return rep, nil
		}
	}
	rep.NoRepro = last.Error()
	return rep, nil
}

const oracleName = "BurntSushi/toml " + runner.OracleVersion

// judge compares both behaviors with those of an independent TOML library.
func judge(a *attempt, r *result) (Verdict, []string) {
	if a.prior {
		// Neither the TOML specification nor go-toml's documentation says
		// what happens to it, so agreeing with another library proves little.
		why := []string{"the difference depends on what the target held before decoding, which the TOML specification does not cover"}
		if r.HasOracle && r.Oracle.Out == r.Before.Out {
			why = append(why, oracleName+" behaves like go-toml before the commit")
		} else if r.HasOracle && r.Oracle.Out == r.After.Out {
			why = append(why, oracleName+" behaves like go-toml after the commit")
		}
		return Unclear, why
	}
	if !r.HasOracle {
		return Unclear, []string{"the call uses go-toml's own types, so no other library can be asked"}
	}
	if a.decode {
		return judgeDecode(r)
	}
	return judgeEncode(r)
}

func judgeDecode(r *result) (Verdict, []string) {
	b, a, o := r.Before, r.After, r.Oracle
	agrees := func(s side) bool { return s.Failed && o.Failed || !s.Failed && !o.Failed && s.Out == o.Out }
	what := func(s side) string {
		if s.Failed {
			return "rejects the input"
		}
		return "accepts the input"
	}
	switch {
	case b.Failed && a.Failed:
		return Unclear, []string{"both versions reject the input, and only the error differs"}
	case agrees(b) && !agrees(a):
		return Bug, []string{fmt.Sprintf("%s %s and agrees with the behavior before the commit, not after", oracleName, what(o))}
	case agrees(a) && !agrees(b):
		return Misuse, []string{fmt.Sprintf("%s %s and agrees with the behavior after the commit; the project relies on the old one", oracleName, what(o))}
	default:
		return Unclear, []string{oracleName + " agrees with neither behavior:\n" + o.Out}
	}
}

func judgeEncode(r *result) (Verdict, []string) {
	b, a, o := r.Before, r.After, r.Oracle
	switch {
	case b.Failed && a.Failed:
		return Unclear, []string{"both versions refuse to encode the value, and only the error differs"}
	case b.Valid && !a.Failed && !a.Valid:
		return Bug, []string{oracleName + " can read the document written before the commit, but not the one written after: " + a.Parsed}
	case a.Valid && !b.Failed && !b.Valid:
		return Misuse, []string{oracleName + " cannot read the document written before the commit; the project relies on invalid output"}
	case b.Valid && a.Valid && b.Parsed == a.Parsed:
		return Unclear, []string{"both documents hold the same data, so only the formatting changed; the project compares text"}
	case o.Valid && b.Valid && b.Parsed == o.Parsed:
		return Bug, []string{"only the document written before the commit holds the same data as the one written by " + oracleName}
	case o.Valid && a.Valid && a.Parsed == o.Parsed:
		return Misuse, []string{"only the document written after the commit holds the same data as the one written by " + oracleName}
	default:
		return Unclear, []string{oracleName + " does not settle which document is right"}
	}
}
