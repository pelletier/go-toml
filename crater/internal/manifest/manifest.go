// Package manifest defines the pinned list of downstream projects.
package manifest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// GoToml is the import path of the module under test.
const GoToml = "github.com/pelletier/go-toml/v2"

// Project is one downstream module pinned to a commit.
type Project struct {
	Module string `json:"module"`
	// Version is the module version (often a pseudo-version) of Commit.
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Branch  string `json:"branch,omitempty"`
	// Requires is the go-toml version in the project's own go.mod.
	Requires string `json:"requires"`
	Stars    int    `json:"stars,omitempty"`
	Notes    string `json:"notes,omitempty"`
}

// Exclusion is a module that was considered and will not be run.
type Exclusion struct {
	Module string `json:"module"`
	Reason string `json:"reason"`
}

// Manifest is the input of a run.
type Manifest struct {
	Projects []Project   `json:"projects"`
	Excluded []Exclusion `json:"excluded"`
}

var commitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Validate checks that every project is pinned and every exclusion explained.
func (m *Manifest) Validate() error {
	seen := map[string]bool{}
	for _, p := range m.Projects {
		if p.Module == "" || p.Version == "" {
			return fmt.Errorf("project %q: module and version are required", p.Module)
		}
		if !commitRE.MatchString(p.Commit) {
			return fmt.Errorf("project %s: commit %q is not a full SHA", p.Module, p.Commit)
		}
		if seen[p.Module] {
			return fmt.Errorf("module %s is listed twice", p.Module)
		}
		seen[p.Module] = true
	}
	for _, e := range m.Excluded {
		if e.Reason == "" {
			return fmt.Errorf("excluded module %s has no reason", e.Module)
		}
		if seen[e.Module] {
			return fmt.Errorf("module %s is listed twice", e.Module)
		}
		seen[e.Module] = true
	}
	return nil
}

// Load reads and validates a manifest.
func Load(path string) (*Manifest, error) {
	var m Manifest
	if err := ReadJSON(path, &m); err != nil {
		return nil, err
	}
	if len(m.Projects) == 0 {
		return nil, errors.New("manifest has no projects")
	}
	return &m, m.Validate()
}

// ReadJSON decodes the JSON file at path into v.
func ReadJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// WriteJSON atomically writes v, so an interrupted run never leaves a partial
// file that a later run would trust.
func WriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return WriteFile(path, append(b, '\n'))
}

// WriteFile atomically writes b to path, creating parent directories.
func WriteFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(f.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
