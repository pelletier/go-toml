package runner

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"
)

// Status is the result of one test, or of one package.
type Status string

// Statuses. A test that never reported a result has no entry at all.
const (
	Pass      Status = "pass"
	Fail      Status = "fail"
	Skip      Status = "skip"
	BuildFail Status = "build-fail"
	Timeout   Status = "timeout"
)

// Result is the result of one test or package.
type Result struct {
	Status Status `json:"status"`
	Output string `json:"output,omitempty"` // kept for failures only
}

// Package is the result of one package.
type Package struct {
	Result

	Tests map[string]Result `json:"tests,omitempty"`
}

// maxOutput bounds the output kept for one test.
const maxOutput = 12 << 10

type event struct {
	Action      string
	Package     string
	Test        string
	Output      string
	ImportPath  string
	FailedBuild string
}

type outputs map[[2]string]*strings.Builder

func (o outputs) add(k [2]string, s string) {
	if o[k] == nil {
		o[k] = &strings.Builder{}
	}
	if o[k].Len() < maxOutput {
		if room := maxOutput - o[k].Len(); len(s) > room {
			s = s[:room] + "\n[output truncated]\n"
		}
		_, _ = o[k].WriteString(s)
	}
}

func (o outputs) get(pkg, test string) string {
	if b := o[[2]string{pkg, test}]; b != nil {
		return strings.ToValidUTF8(b.String(), "\uFFFD")
	}
	return ""
}

// parse reads the output of go test -json. Packages in want that never
// finished are reported as timeouts, because only a killed run leaves them so.
func parse(r io.Reader, want []string) map[string]*Package {
	out := outputs{}
	pkgs := map[string]*Package{}
	timedOut := map[string]bool{}
	started := map[string]map[string]bool{}
	get := func(name string) *Package {
		if pkgs[name] == nil {
			pkgs[name] = &Package{Tests: map[string]Result{}}
			started[name] = map[string]bool{}
		}
		return pkgs[name]
	}
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		var e event
		if len(line) > 0 && line[0] == '{' && json.Unmarshal(line, &e) == nil {
			switch e.Action {
			case "build-output":
				out.add([2]string{"build " + e.ImportPath}, e.Output)
			case "run":
				get(e.Package)
				started[e.Package][e.Test] = true
			case "output":
				if strings.HasPrefix(e.Output, "panic: test timed out after ") {
					timedOut[e.Package] = true
				}
				out.add([2]string{e.Package, e.Test}, e.Output)
			case "pass", "fail", "skip":
				p := get(e.Package)
				res := Result{Status: Status(e.Action)}
				if e.Action == "fail" {
					res.Output = out.get(e.Package, e.Test)
				}
				if e.Test != "" {
					p.Tests[e.Test] = res
					break
				}
				if e.FailedBuild != "" {
					res.Status = BuildFail
					res.Output = out.get("build "+e.FailedBuild, "") + res.Output
				}
				p.Result = res
			}
		}
		if err != nil {
			break
		}
	}
	for _, name := range want {
		p := get(name)
		switch {
		case p.Status == Pass:
			continue
		case p.Status == "" || p.Status == Fail && timedOut[name]:
			p.Status = Timeout
			p.Output = out.get(name, "")
			for t := range started[name] {
				if r := p.Tests[t]; r.Status == "" || r.Status == Fail && strings.Contains(r.Output, "panic: test timed out after ") {
					p.Tests[t] = Result{Status: Timeout, Output: out.get(name, t)}
				}
			}
		case p.Status == Fail && strings.Contains(p.Output, "[setup failed]"):
			p.Status = BuildFail
		}
	}
	return pkgs
}
