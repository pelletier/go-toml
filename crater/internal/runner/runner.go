// Package runner downloads downstream projects and runs their tests against a
// given go-toml.
package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/pelletier/go-toml/crater/internal/manifest"
	"github.com/pelletier/go-toml/crater/internal/sandbox"
)

// formatVersion invalidates cached results when their meaning changes.
const formatVersion = "1"

const (
	modVolume = "crater-mod"
	// programCache is the build cache of programs written by Crater itself.
	programCache = "crater-cache-programs"
)

// Oracle is a second TOML library, used to judge behavior changes.
const (
	Oracle        = "github.com/BurntSushi/toml"
	OracleVersion = "v1.6.0"
)

// Runner runs tests and caches their results.
type Runner struct {
	State    string // directory for cached results
	Repo     string // local go-toml repository
	Baseline string // go-toml release, for example v2.4.3
	Images   *sandbox.Images
	Limits   sandbox.Limits
	// TestTimeout is the -timeout of go test, per package.
	TestTimeout time.Duration
	Log         io.Writer

	mu    sync.Mutex
	tomls map[string]*sync.Once
	errs  map[string]error
}

// Toml identifies the go-toml to test against.
type Toml struct {
	Commit string `json:"commit"`
	// Release is set when the published module is used as is. Otherwise
	// Commit is taken from the local repository through a replace directive.
	Release string `json:"release,omitempty"`
}

func (t Toml) String() string {
	if t.Release != "" {
		return t.Release
	}
	return t.Commit[:12]
}

// Prepared is a downloaded project.
type Prepared struct {
	Packages []string `json:"packages"`
	// Reason is set when the project cannot be tested.
	Reason string `json:"reason,omitempty"`
}

// Run is one execution of go test.
type Run struct {
	Packages map[string]*Package `json:"packages"`
	Seconds  float64             `json:"seconds"`
	Killed   string              `json:"killed,omitempty"`
	// Failure is set when go test could not produce any result.
	Failure string `json:"failure,omitempty"`
	Cached  bool   `json:"-"`
}

func hash(v ...any) string {
	h := sha256.New()
	_ = json.NewEncoder(h).Encode(v)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func (r *Runner) logf(format string, a ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, _ = fmt.Fprintf(r.Log, time.Now().Format("15:04:05 ")+format+"\n", a...)
}

func (r *Runner) projectKey(p *manifest.Project) string {
	name := strings.NewReplacer("/", "_", ".", "_").Replace(strings.TrimPrefix(p.Module, "github.com/"))
	return name + "-" + p.Commit[:12] + "-" + hash(p.Module, p.Version, r.Baseline, fetchScript, r.Images.Key)[:8]
}

func (r *Runner) srcVolume(p *manifest.Project) string   { return "crater-src-" + r.projectKey(p) }
func (r *Runner) cacheVolume(p *manifest.Project) string { return "crater-cache-" + r.projectKey(p) }

// fetchScript has network access. It downloads and lists code, and never
// compiles or runs it.
const fetchScript = `set -eu
export GOPROXY=https://proxy.golang.org GOCACHE=/work/cache
mkdir -p /work/home /work/tmp
go mod download -json "$1@$2" > /work/meta.json || { cat /work/meta.json >&2; exit 1; }
cat /work/meta.json
dir=$(sed -n 's/^\t"Dir": "\(.*\)",\{0,1\}$/\1/p' /work/meta.json)
cp -r "$dir/." /src/
chmod -R u+w /src
cd /src
go get "$3@$4" >&2
go list -e -test -deps ./... > /dev/null
go list -m -json "$3"
go list -e -json=ImportPath,Imports,TestImports,XTestImports,Deps,TestGoFiles,XTestGoFiles ./...
`

// Fetch downloads a project and its dependencies, and selects the packages to
// test.
func (r *Runner) Fetch(ctx context.Context, p *manifest.Project) (*Prepared, error) {
	path := filepath.Join(r.State, "projects", r.projectKey(p)+".json")
	src := r.srcVolume(p)
	var prep Prepared
	if manifest.ReadJSON(path, &prep) == nil && (prep.Reason != "" || sandbox.VolumeExists(ctx, src)) {
		return &prep, nil
	}
	r.logf("fetch     %s", p.Module)
	// A volume without a state file is left over from an interrupted fetch.
	if err := sandbox.RemoveVolume(ctx, src); err != nil {
		return nil, err
	}
	for _, v := range []string{src, modVolume} {
		if err := sandbox.CreateVolume(ctx, v); err != nil {
			return nil, err
		}
	}
	var out bytes.Buffer
	o, err := sandbox.Run(ctx, &sandbox.Spec{
		Image: r.Images.Fetch, Network: true, Script: fetchScript,
		Args:   []string{p.Module, p.Version, manifest.GoToml, r.Baseline},
		Mounts: []sandbox.Mount{{Volume: src, Path: "/src"}, {Volume: modVolume, Path: "/mod"}},
		Stdout: &out, Limits: r.Limits,
	})
	if err != nil {
		return nil, err
	}
	if o.Killed != "" || o.ExitCode != 0 {
		return nil, fmt.Errorf("download failed: %s%s", o.Killed, lastLines(o.Stderr, 4))
	}
	prep, err = r.readFetch(p, &out)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.Module, err)
	}
	return &prep, manifest.WriteJSON(path, prep)
}

func (r *Runner) readFetch(p *manifest.Project, out io.Reader) (prep Prepared, err error) {
	dec := json.NewDecoder(out)
	var meta struct{ Origin struct{ Hash string } }
	if err := dec.Decode(&meta); err != nil {
		return prep, fmt.Errorf("reading module metadata: %w", err)
	}
	if h := meta.Origin.Hash; h != "" && h != p.Commit {
		return prep, fmt.Errorf("version %s is commit %s, but the manifest pins %s", p.Version, h, p.Commit)
	}
	var toml struct {
		Version string
		Replace *struct{ Path string }
	}
	if err := dec.Decode(&toml); err != nil {
		return prep, fmt.Errorf("reading go-toml version: %w", err)
	}
	switch {
	case toml.Replace != nil:
		prep.Reason = "its go.mod already replaces go-toml with " + toml.Replace.Path
	case toml.Version != r.Baseline:
		prep.Reason = fmt.Sprintf("resolves to go-toml %s instead of the baseline %s", toml.Version, r.Baseline)
	}
	var all []listed
	for {
		var l listed
		err := dec.Decode(&l)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return prep, fmt.Errorf("reading package list: %w", err)
		}
		all = append(all, l)
	}
	prep.Packages = selectPackages(all)
	if prep.Reason == "" && len(prep.Packages) == 0 {
		prep.Reason = "no package that depends on go-toml has tests"
	}
	return prep, nil
}

// CommitVolume loads a commit of the local repository into a volume.
func (r *Runner) CommitVolume(ctx context.Context, commit string) (string, error) {
	r.mu.Lock()
	if r.tomls == nil {
		r.tomls, r.errs = map[string]*sync.Once{}, map[string]error{}
	}
	if r.tomls[commit] == nil {
		r.tomls[commit] = &sync.Once{}
	}
	once := r.tomls[commit]
	r.mu.Unlock()

	name := "crater-toml-" + commit
	once.Do(func() {
		err := r.loadCommit(ctx, commit, name)
		r.mu.Lock()
		r.errs[commit] = err
		r.mu.Unlock()
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	return name, r.errs[commit]
}

func (r *Runner) loadCommit(ctx context.Context, commit, name string) error {
	tar, err := r.Archive(ctx, commit)
	if err != nil {
		return err
	}
	return r.TarVolume(ctx, name, tar)
}

// Archive returns a tar of a commit of the local repository.
func (r *Runner) Archive(ctx context.Context, commit string) ([]byte, error) {
	git := exec.CommandContext(ctx, "git", "-C", r.Repo, "archive", "--format=tar", commit) //nolint:gosec // commit is a SHA
	tar, err := git.Output()
	if err != nil {
		return nil, fmt.Errorf("git archive %s: %w", commit, err)
	}
	return tar, nil
}

// TarVolume unpacks a tar into a volume.
func (r *Runner) TarVolume(ctx context.Context, name string, tar []byte) error {
	if err := sandbox.CreateVolume(ctx, name); err != nil {
		return err
	}
	o, err := sandbox.Run(ctx, &sandbox.Spec{
		Image: r.Images.Test, Script: "tar -x -C /toml", Stdin: bytes.NewReader(tar),
		Mounts: []sandbox.Mount{{Volume: name, Path: "/toml"}}, Limits: r.Limits,
	})
	if err != nil {
		return err
	}
	if o.ExitCode != 0 {
		return fmt.Errorf("unpacking %s: %s", name, o.Stderr)
	}
	return nil
}

// testScript has no network access. The source is copied so that every run
// starts from the same files.
const testScript = `set -eu
export GOPROXY=off
mkdir -p /work/home /work/tmp
cp -r /src /work/src
cd /work/src
if [ "$1" = replace ]; then go mod edit -replace "$2=/toml"; fi
timeout=$3
shift 3
exec go test -json -count=1 -timeout "$timeout" "$@"
`

// Test runs the tests of packages against t. n numbers repeated runs, which
// are cached separately. extra arguments go to go test.
func (r *Runner) Test(ctx context.Context, p *manifest.Project, t Toml, packages []string, n int, extra ...string) (*Run, error) {
	key := hash(formatVersion, p.Module, p.Commit, t, r.Images.Key, r.Limits, r.TestTimeout, testScript, packages, extra, n)
	path := filepath.Join(r.State, "runs", r.projectKey(p), t.Commit[:12]+"-"+key+".json")
	var run Run
	if manifest.ReadJSON(path, &run) == nil {
		run.Cached = true
		run.normalize()
		return &run, nil
	}
	mounts := []sandbox.Mount{
		{Volume: r.srcVolume(p), Path: "/src", ReadOnly: true},
		{Volume: modVolume, Path: "/mod", ReadOnly: true},
		{Volume: r.cacheVolume(p), Path: "/cache"},
	}
	mode := "release"
	if t.Release == "" {
		v, err := r.CommitVolume(ctx, t.Commit)
		if err != nil {
			return nil, err
		}
		mode = "replace"
		mounts = append(mounts, sandbox.Mount{Volume: v, Path: "/toml", ReadOnly: true})
	}
	if err := sandbox.CreateVolume(ctx, r.cacheVolume(p)); err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	done := make(chan map[string]*Package, 1)
	go func() { done <- parse(pr, packages) }()
	args := append([]string{mode, manifest.GoToml, r.TestTimeout.String()}, extra...)
	o, err := sandbox.Run(ctx, &sandbox.Spec{
		Image: r.Images.Test, Script: testScript, Args: append(args, packages...),
		Mounts: mounts, Stdout: pw, Limits: r.Limits,
	})
	_ = pw.Close()
	run = Run{Packages: <-done}
	if err != nil {
		return nil, err
	}
	run.Seconds, run.Killed = o.Duration.Seconds(), o.Killed
	if o.Killed == "" && o.ExitCode != 0 && !anyFailure(run.Packages) {
		// The go command refused to start, so nothing was compiled.
		run.Failure = lastLines(o.Stderr, 10)
		for _, p := range run.Packages {
			p.Result = Result{Status: BuildFail, Output: run.Failure}
		}
	}
	r.logf("%-9s %s run %d: %s", t, p.Module, n, run.summary())
	err = manifest.WriteJSON(path, run)
	run.normalize()
	return &run, err
}

var addressRE = regexp.MustCompile(`0x[0-9a-f]{5,16}\b`)

// AnyAddress replaces memory addresses in test names.
const AnyAddress = "0xADDRESS"

// normalize makes test names comparable between builds. Some projects print
// pointers in them, and those are the same in every run of one binary, but not
// after go-toml changed.
func (r *Run) normalize() {
	for _, p := range r.Packages {
		for name, res := range p.Tests {
			n := addressRE.ReplaceAllString(name, AnyAddress)
			if n == name {
				continue
			}
			delete(p.Tests, name)
			// Names can now collide. The worst result stands for all.
			if old, ok := p.Tests[n]; !ok || old.Status == Pass || old.Status == Skip {
				p.Tests[n] = res
			}
		}
	}
}

// Trace runs one package against the go-toml in volume, which must be an
// instrumented copy, and returns the calls it logged. run is the -run pattern.
func (r *Runner) Trace(ctx context.Context, p *manifest.Project, volume, pkg, run string) ([]byte, error) {
	script := strings.Replace(testScript, "exec go test", "go test", 1)
	script = strings.Replace(script, `"$@"`, `"$@" > /dev/null || true`, 1) + "cat /work/crater-trace.jsonl 2>/dev/null || true\n"
	args := []string{"replace", manifest.GoToml, r.TestTimeout.String()}
	if run != "" {
		args = append(args, "-run", run)
	}
	var out bytes.Buffer
	o, err := sandbox.Run(ctx, &sandbox.Spec{
		Image: r.Images.Test, Script: script, Args: append(args, pkg), Stdout: &out, Limits: r.Limits,
		Mounts: []sandbox.Mount{
			{Volume: r.srcVolume(p), Path: "/src", ReadOnly: true},
			{Volume: modVolume, Path: "/mod", ReadOnly: true},
			{Volume: r.cacheVolume(p), Path: "/cache"},
			{Volume: volume, Path: "/toml", ReadOnly: true},
		},
	})
	if err != nil {
		return nil, err
	}
	if o.Killed != "" || o.ExitCode != 0 {
		return nil, fmt.Errorf("trace failed: %s%s", o.Killed, lastLines(o.Stderr, 5))
	}
	return out.Bytes(), nil
}

// anyFailure reports whether a failed go test is explained by its packages.
func anyFailure(pkgs map[string]*Package) bool {
	for _, p := range pkgs {
		if p.Status == Fail || p.Status == BuildFail {
			return true
		}
	}
	return false
}

func (r *Run) summary() string {
	n := map[Status]int{}
	for _, p := range r.Packages {
		n[p.Status]++
	}
	s := fmt.Sprintf("%d packages ok, %d failed, %d not built, %d timed out in %.0fs",
		n[Pass], n[Fail], n[BuildFail], n[Timeout], r.Seconds)
	if r.Killed != "" {
		s += " (killed: " + r.Killed + ")"
	}
	return s
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// StateDir returns the default state directory.
func StateDir() (string, error) {
	d, err := os.UserCacheDir()
	return filepath.Join(d, "go-toml-crater"), err
}

// FetchOracle downloads the second TOML library.
func (r *Runner) FetchOracle(ctx context.Context) error {
	if err := sandbox.CreateVolume(ctx, modVolume); err != nil {
		return err
	}
	o, err := sandbox.Run(ctx, &sandbox.Spec{
		Image: r.Images.Fetch, Network: true, Limits: r.Limits,
		Script: `mkdir -p /work/home /work/tmp && GOPROXY=https://proxy.golang.org go mod download "$1@$2"`,
		Args:   []string{Oracle, OracleVersion},
		Mounts: []sandbox.Mount{{Volume: modVolume, Path: "/mod"}},
	})
	if err == nil && o.ExitCode != 0 {
		err = fmt.Errorf("downloading %s: %s", Oracle, o.Stderr)
	}
	return err
}

// Program runs the main package of a module given as a tar, without network,
// and returns its output. The program may contain types of a downstream
// project, so it is treated as untrusted too.
func (r *Runner) Program(ctx context.Context, tar []byte, args ...string) (string, error) {
	if err := sandbox.CreateVolume(ctx, programCache); err != nil {
		return "", err
	}
	var out bytes.Buffer
	o, err := sandbox.Run(ctx, &sandbox.Spec{
		Image: r.Images.Test, Stdin: bytes.NewReader(tar), Stdout: &out, Limits: r.Limits,
		Script: `set -e
mkdir -p /work/home /work/tmp /work/src
cd /work/src
tar -x
GOPROXY=off GOSUMDB=off GOFLAGS=-mod=mod exec go run "$@" .`,
		Args: args,
		Mounts: []sandbox.Mount{
			{Volume: modVolume, Path: "/mod", ReadOnly: true},
			{Volume: programCache, Path: "/cache"},
		},
	})
	if err != nil {
		return "", err
	}
	if o.Killed != "" || o.ExitCode != 0 {
		return out.String(), fmt.Errorf("program failed: %s%s", o.Killed, lastLines(o.Stderr, 15))
	}
	return out.String(), nil
}
