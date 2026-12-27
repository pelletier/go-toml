// Command crater tests a go-toml commit against real downstream projects and
// reports what it breaks. See README.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pelletier/go-toml/crater/internal/classify"
	"github.com/pelletier/go-toml/crater/internal/discover"
	"github.com/pelletier/go-toml/crater/internal/manifest"
	"github.com/pelletier/go-toml/crater/internal/report"
	"github.com/pelletier/go-toml/crater/internal/runner"
	"github.com/pelletier/go-toml/crater/internal/sandbox"
	"github.com/pelletier/go-toml/crater/internal/triage"
)

const usage = `Usage: crater <command> [flags]

  discover  find modules that require go-toml/v2 and write a manifest
  fetch     download the projects of a manifest and their dependencies
  run       test a candidate, then triage and report (runs fetch if needed)
  triage    triage the regressions in results.json again
  report    render results.json again
  clean     remove Crater's containers, volumes and cached results

Run "crater <command> -h" for the flags of a command.
`

type options struct {
	manifest, repo, state, out, only string
	candidate, baseline, image, ca   string
	jobs, baselineRuns, reruns       int
	testTimeout                      time.Duration
	limits                           sandbox.Limits
	noTriage                         bool
	base                             string
	maxRepos, limit                  int
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	regressions, err := command(ctx, os.Args[1], os.Args[2:])
	stop()
	switch {
	case errors.Is(err, flag.ErrHelp):
	case err != nil:
		fmt.Fprintln(os.Stderr, "crater:", err)
		os.Exit(2)
	case regressions > 0:
		os.Exit(1)
	}
}

func command(ctx context.Context, name string, args []string) (regressions int, err error) {
	state, err := runner.StateDir()
	if err != nil {
		return 0, err
	}
	o := options{limits: sandbox.DefaultLimits}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.StringVar(&o.manifest, "manifest", "manifest.json", "manifest `file`")
	fs.StringVar(&o.state, "state", state, "`directory` of cached results")
	fs.StringVar(&o.baseline, "baseline", "v2.4.3", "go-toml `release` to compare with")
	switch name {
	case "discover":
		fs.StringVar(&o.base, "base", "", "manifest `file` whose projects and exclusions are kept")
		fs.IntVar(&o.maxRepos, "max-repos", 250, "number of most-starred repositories to look at, 0 for all")
		fs.IntVar(&o.limit, "limit", 20, "number of projects in the manifest")
	case "fetch", "run", "triage":
		fs.StringVar(&o.repo, "repo", "..", "`directory` of the go-toml repository")
		fs.StringVar(&o.image, "image", "golang:1.27.5", "Go `image` to run in")
		fs.StringVar(&o.ca, "ca", os.Getenv("CRATER_CA"), "`file` with the certificate authorities needed to reach the module proxy")
		fs.StringVar(&o.only, "only", "", "only projects whose module path contains this `text`")
		fs.IntVar(&o.jobs, "jobs", 3, "number of projects to run at once")
		fs.StringVar(&o.limits.CPUs, "cpus", o.limits.CPUs, "CPUs of a container")
		fs.StringVar(&o.limits.Memory, "memory", o.limits.Memory, "memory of a container")
		fs.DurationVar(&o.limits.Timeout, "timeout", o.limits.Timeout, "time limit of a container")
		fs.DurationVar(&o.testTimeout, "test-timeout", 4*time.Minute, "time limit of the tests of one package")
		if name != "fetch" {
			fs.StringVar(&o.out, "out", "crater-out", "output `directory`")
		}
		if name == "run" {
			fs.StringVar(&o.candidate, "candidate", "HEAD", "go-toml branch or `commit` to test")
			fs.IntVar(&o.baselineRuns, "baseline-runs", 3, "number of baseline runs, to detect flaky tests")
			fs.IntVar(&o.reruns, "reruns", 3, "number of times a changed result is run again")
			fs.BoolVar(&o.noTriage, "no-triage", false, "only classify")
		}
	case "report":
		fs.StringVar(&o.out, "out", "crater-out", "`directory` of results.json")
	case "clean":
	default:
		return 0, fmt.Errorf("unknown command %q\n\n%s", name, usage)
	}
	if err := fs.Parse(args); err != nil {
		return 0, err
	}
	if fs.NArg() > 0 {
		return 0, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	switch name {
	case "discover":
		return 0, o.discover(ctx)
	case "fetch":
		return 0, o.fetch(ctx)
	case "run":
		return o.run(ctx)
	case "triage":
		return 0, o.triageAgain(ctx)
	case "report":
		var res report.Results
		if err := manifest.ReadJSON(filepath.Join(o.out, "results.json"), &res); err != nil {
			return 0, err
		}
		return 0, o.write(&res)
	default:
		if err := sandbox.Clean(ctx); err != nil {
			return 0, err
		}
		for _, d := range []string{"projects", "runs"} {
			if err := os.RemoveAll(filepath.Join(o.state, d)); err != nil {
				return 0, err
			}
		}
		return 0, nil
	}
}

func (o *options) discover(ctx context.Context) error {
	opt := discover.Options{Baseline: o.baseline, MaxRepos: o.maxRepos, Limit: o.limit, Log: os.Stderr}
	if o.base != "" {
		base, err := manifest.Load(o.base)
		if err != nil {
			return err
		}
		opt.Base = base
	}
	m, err := discover.Run(ctx, opt)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%d projects, %d modules excluded\n", len(m.Projects), len(m.Excluded))
	return manifest.WriteJSON(o.manifest, m)
}

func (o *options) setup(ctx context.Context) (*runner.Runner, *manifest.Manifest, error) {
	m, err := manifest.Load(o.manifest)
	if err != nil {
		return nil, nil, err
	}
	var kept []manifest.Project
	for _, p := range m.Projects {
		if strings.Contains(p.Module, o.only) {
			kept = append(kept, p)
		}
	}
	if m.Projects = kept; len(kept) == 0 {
		return nil, nil, fmt.Errorf("no project matches %q", o.only)
	}
	images, err := sandbox.BuildImages(ctx, o.image, o.ca)
	if err != nil {
		return nil, nil, err
	}
	return &runner.Runner{
		State: o.state, Repo: o.repo, Baseline: o.baseline, Images: images, Limits: o.limits,
		TestTimeout: o.testTimeout, Log: os.Stderr,
	}, m, nil
}

// each calls f for every project, o.jobs at a time, and stops at the first
// error.
func (o *options) each(ctx context.Context, ps []manifest.Project, f func(context.Context, int, *manifest.Project) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(1, o.jobs))
	for i := range ps {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if ctx.Err() != nil {
				return
			}
			if err := f(ctx, i, &ps[i]); err != nil {
				cancel(fmt.Errorf("%s: %w", ps[i].Module, err))
			}
		})
	}
	wg.Wait()
	return context.Cause(ctx)
}

func (o *options) fetch(ctx context.Context) error {
	r, m, err := o.setup(ctx)
	if err != nil {
		return err
	}
	return o.each(ctx, m.Projects, func(ctx context.Context, _ int, p *manifest.Project) error {
		prep, err := r.Fetch(ctx, p)
		if err == nil {
			fmt.Fprintf(os.Stderr, "%s: %d packages to test %s\n", p.Module, len(prep.Packages), prep.Reason)
		}
		return err
	})
}

func (o *options) git(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", o.repo}, args...)...).Output() //nolint:gosec // fixed commands
	return strings.TrimSpace(string(out)), err
}

// resolve returns the commit of the candidate. Results are cached by commit,
// so uncommitted changes would silently not be tested.
func (o *options) resolve(ctx context.Context) (string, error) {
	commit, err := o.git(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", o.candidate+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("%q is not a commit of %s", o.candidate, o.repo)
	}
	head, err := o.git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if commit != head {
		return commit, nil
	}
	dirty, err := o.git(ctx, "status", "--porcelain", "--", ":/", ":(exclude,top)crater")
	if err != nil {
		return "", err
	}
	if dirty != "" {
		return "", errors.New("the go-toml repository has uncommitted changes; commit them first")
	}
	return commit, nil
}

func (o *options) run(ctx context.Context) (int, error) {
	commit, err := o.resolve(ctx)
	if err != nil {
		return 0, err
	}
	r, m, err := o.setup(ctx)
	if err != nil {
		return 0, err
	}
	base, err := discover.Commit(ctx, o.baseline)
	if err != nil {
		return 0, err
	}
	res := &report.Results{
		Started: time.Now(), Baseline: runner.Toml{Commit: base, Release: o.baseline}, BaselineRuns: max(1, o.baselineRuns), Reruns: o.reruns,
		Candidate: runner.Toml{Commit: commit}, CandidateRef: o.candidate, GoImage: o.image, Limits: o.limits, Excluded: m.Excluded,
	}
	results := make([]*report.Project, len(m.Projects))
	reasons := make([]string, len(m.Projects))
	err = o.each(ctx, m.Projects, func(ctx context.Context, i int, p *manifest.Project) error {
		prep, err := r.Fetch(ctx, p)
		if err != nil {
			return err
		}
		if reasons[i] = prep.Reason; prep.Reason != "" {
			return nil
		}
		results[i], err = o.project(ctx, r, res, p, prep)
		return err
	})
	if err != nil {
		return 0, err
	}
	for i, p := range results {
		if p == nil {
			res.Excluded = append(res.Excluded, manifest.Exclusion{Module: m.Projects[i].Module, Reason: reasons[i]})
			continue
		}
		res.Projects = append(res.Projects, p)
	}
	if len(res.Projects) == 0 {
		return 0, fmt.Errorf("nothing was tested: %s: %s", m.Projects[0].Module, reasons[0])
	}
	o.count(res)
	n := res.Counts[classify.Regression]
	// Save before the triage, which can take a while.
	if err := o.write(res); err != nil {
		return n, err
	}
	if n > 0 && !o.noTriage {
		if err := o.triage(ctx, r, res); err != nil {
			return n, err
		}
		if err := o.write(res); err != nil {
			return n, err
		}
	}
	fmt.Fprintf(os.Stderr, "%d regressions in %d projects; report in %s\n", n, len(res.Projects), filepath.Join(o.out, "index.html"))
	return n, nil
}

func (o *options) project(
	ctx context.Context, r *runner.Runner, res *report.Results, p *manifest.Project, prep *runner.Prepared,
) (*report.Project, error) {
	out := &report.Project{
		Project: *p, Packages: prep.Packages, Counts: map[classify.Class]int{}, Findings: []classify.Finding{},
	}
	var base, cand []*runner.Run
	test := func(t runner.Toml, packages []string, n int) (*runner.Run, error) {
		run, err := r.Test(ctx, p, t, packages, n)
		if err == nil {
			out.Seconds += run.Seconds
		}
		return run, err
	}
	for n := range res.BaselineRuns {
		run, err := test(res.Baseline, prep.Packages, n+1)
		if err != nil {
			return nil, err
		}
		base = append(base, run)
	}
	run, err := test(res.Candidate, prep.Packages, 1)
	if err != nil {
		return nil, err
	}
	cand = append(cand, run)
	if again := classify.NeedsRerun(base, run); len(again) > 0 {
		for n := range o.reruns {
			run, err := test(res.Candidate, again, n+2)
			if err != nil {
				return nil, err
			}
			cand = append(cand, run)
		}
	}
	for _, f := range classify.Compare(base, cand) {
		out.Counts[f.Class]++
		if f.Class != classify.Pass && f.Class != classify.Skipped || f.Detail != "" {
			out.Findings = append(out.Findings, f)
		}
	}
	return out, nil
}

func (o *options) count(res *report.Results) {
	res.Counts = map[classify.Class]int{}
	for _, p := range res.Projects {
		for c, n := range p.Counts {
			res.Counts[c] += n
		}
	}
	res.Finished = time.Now()
}

func (o *options) triage(ctx context.Context, r *runner.Runner, res *report.Results) error {
	if err := r.FetchOracle(ctx); err != nil {
		return err
	}
	t := &triage.Triager{
		Runner: r, Baseline: res.Baseline, Candidate: res.Candidate, Program: r.Program,
		Logf: func(f string, a ...any) { fmt.Fprintf(os.Stderr, time.Now().Format("15:04:05 ")+f+"\n", a...) },
	}
	for _, p := range res.Projects {
		var bad []classify.Finding
		for _, f := range p.Findings {
			if f.Class == classify.Regression {
				bad = append(bad, f)
			}
		}
		if len(bad) == 0 {
			continue
		}
		var err error
		if p.Triage, err = t.Project(ctx, &p.Project, bad); err != nil {
			return fmt.Errorf("triage of %s: %w", p.Module, err)
		}
	}
	res.Finished = time.Now()
	return nil
}

func (o *options) triageAgain(ctx context.Context) error {
	r, _, err := o.setup(ctx)
	if err != nil {
		return err
	}
	var res report.Results
	if err := manifest.ReadJSON(filepath.Join(o.out, "results.json"), &res); err != nil {
		return err
	}
	if err := o.triage(ctx, r, &res); err != nil {
		return err
	}
	return o.write(&res)
}

func (o *options) write(res *report.Results) error {
	if err := manifest.WriteJSON(filepath.Join(o.out, "results.json"), res); err != nil {
		return err
	}
	page, err := report.HTML(res)
	if err != nil {
		return err
	}
	return manifest.WriteFile(filepath.Join(o.out, "index.html"), page)
}
