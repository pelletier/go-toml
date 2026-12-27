// Package report defines the results of a run and renders them as HTML.
package report

import (
	"bytes"
	_ "embed"
	"html/template"
	"strings"
	"time"

	"github.com/pelletier/go-toml/crater/internal/classify"
	"github.com/pelletier/go-toml/crater/internal/manifest"
	"github.com/pelletier/go-toml/crater/internal/runner"
	"github.com/pelletier/go-toml/crater/internal/sandbox"
	"github.com/pelletier/go-toml/crater/internal/triage"
)

// Project is the result of one downstream project.
type Project struct {
	manifest.Project

	Packages []string               `json:"packages"`
	Counts   map[classify.Class]int `json:"counts"`
	// Findings leaves out tests that passed or were skipped everywhere.
	Findings []classify.Finding `json:"findings"`
	Triage   []*triage.Report   `json:"triage,omitempty"`
	Seconds  float64            `json:"seconds"`
}

// Results is the content of results.json.
type Results struct {
	Started      time.Time              `json:"started"`
	Finished     time.Time              `json:"finished"`
	Baseline     runner.Toml            `json:"baseline"`
	BaselineRuns int                    `json:"baseline_runs"`
	Reruns       int                    `json:"reruns"`
	Candidate    runner.Toml            `json:"candidate"`
	CandidateRef string                 `json:"candidate_ref"`
	GoImage      string                 `json:"go_image"`
	Limits       sandbox.Limits         `json:"limits"`
	Counts       map[classify.Class]int `json:"counts"`
	Projects     []*Project             `json:"projects"`
	Excluded     []manifest.Exclusion   `json:"excluded"`
}

//go:embed report.html.tmpl
var page string

var tmpl = template.Must(template.New("report").Funcs(template.FuncMap{
	"short": func(s string) string { return s[:min(len(s), 10)] },
	"join":  joinStatus,
	"slug":  func(c classify.Class) string { return strings.ReplaceAll(string(c), " ", "-") },
	"of": func(p *Project, c classify.Class) []classify.Finding {
		var out []classify.Finding
		for _, f := range p.Findings {
			if f.Class == c {
				out = append(out, f)
			}
		}
		return out
	},
	"minutes": func(a, b time.Time) string { return b.Sub(a).Round(time.Second).String() },
	"other": func() []classify.Class {
		return []classify.Class{
			classify.Flaky, classify.Fixed, classify.AlreadyBroken, classify.BuildFailure, classify.Environment, classify.Timeout,
		}
	},
}).Parse(page))

func joinStatus(ss []runner.Status) string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = string(s)
	}
	return strings.Join(out, ", ")
}

// HTML renders a self-contained page.
func HTML(r *Results) ([]byte, error) {
	var b bytes.Buffer
	err := tmpl.Execute(&b, map[string]any{"R": r, "Classes": classify.Classes, "Regressions": r.Counts[classify.Regression]})
	return b.Bytes(), err
}
