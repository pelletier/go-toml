package runner

import (
	"sort"
	"strings"

	"github.com/pelletier/go-toml/crater/internal/manifest"
)

// listed is the part of go list's output that selection needs.
type listed struct {
	ImportPath   string
	Imports      []string
	TestImports  []string
	XTestImports []string
	Deps         []string
	TestGoFiles  []string
	XTestGoFiles []string
}

func isGoToml(p string) bool {
	return p == manifest.GoToml || strings.HasPrefix(p, manifest.GoToml+"/")
}

// selectPackages returns the packages with tests that import go-toml, or that
// depend on a package of the same module that does.
func selectPackages(all []listed) []string {
	users := map[string]bool{}
	byPath := map[string]listed{}
	for _, p := range all {
		byPath[p.ImportPath] = p
		for _, i := range p.Imports {
			if isGoToml(i) {
				users[p.ImportPath] = true
			}
		}
	}
	reaches := func(paths []string) bool {
		for _, p := range paths {
			if users[p] || isGoToml(p) {
				return true
			}
			for _, d := range byPath[p].Deps {
				if users[d] {
					return true
				}
			}
		}
		return false
	}
	var out []string
	for _, p := range all {
		if len(p.TestGoFiles)+len(p.XTestGoFiles) == 0 {
			continue
		}
		if reaches([]string{p.ImportPath}) || reaches(p.TestImports) || reaches(p.XTestImports) {
			out = append(out, p.ImportPath)
		}
	}
	sort.Strings(out)
	return out
}
