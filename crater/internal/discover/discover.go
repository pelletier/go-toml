// Package discover finds public modules that directly require go-toml/v2.
package discover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pelletier/go-toml/crater/internal/manifest"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

const (
	importersURL = "https://pkg.go.dev/" + manifest.GoToml + "?tab=importedby"
	starsURL     = "https://api.deps.dev/v3/projects/"
	proxyURL     = "https://proxy.golang.org/"
)

// The module proxy does not say which branch is the default, so these are all
// tried and the most recent commit wins.
var branches = []string{"main", "master", "develop", "dev"}

// Options configure a discovery.
type Options struct {
	Base     *manifest.Manifest // projects and exclusions to keep as they are
	Baseline string             // go-toml release that projects will be tested against
	MaxRepos int                // most-starred repositories to look at, 0 for all
	Limit    int                // number of projects wanted in the manifest
	Log      io.Writer
}

type client struct {
	http  *http.Client
	proxy string
}

var errNotFound = errors.New("not found")

var transientRE = regexp.MustCompile(`(?i)timed out|timeout|temporar|deadline|too many|disconnect|connection|internal error|unavailable`)

func (c *client) get(ctx context.Context, u string) ([]byte, error) {
	var last error
	for attempt := range 4 {
		if attempt > 0 {
			select {
			case <-time.After(time.Duration(attempt*attempt*3) * time.Second):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
		if err != nil {
			return nil, err
		}
		resp, err := c.http.Do(req)
		if err != nil {
			last = err
			continue
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		_ = resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
			// The proxy also answers 404 when its own fetch did not finish.
			if !transientRE.Match(b) {
				return nil, errNotFound
			}
			last = fmt.Errorf("%s: %s", u, summary(b))
		case resp.StatusCode != http.StatusOK:
			last = fmt.Errorf("%s: %s", u, resp.Status)
		case err != nil:
			last = err
		case strings.HasPrefix(u, c.proxy) && len(b) == 0, strings.HasSuffix(u, ".info") && !json.Valid(b):
			last = fmt.Errorf("%s: truncated answer", u)
		default:
			return b, nil
		}
	}
	return nil, last
}

// summary shortens the output of the version control tools that the proxy
// includes in its errors.
func summary(b []byte) string {
	line, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	return line[:min(len(line), 200)]
}

var importerRE = regexp.MustCompile(`class="u-breakWord" href="/([^"?#]+)"`)

func parseImporters(page []byte) []string {
	var out []string
	for _, m := range importerRE.FindAllSubmatch(page, -1) {
		out = append(out, string(m[1]))
	}
	return out
}

type repo struct {
	path     string
	packages []string
	stars    int
}

// groupRepos groups packages by repository. Only hosts whose repositories are
// always the first three path elements are supported.
func groupRepos(packages []string) (repos []*repo, unsupported []string) {
	byPath := map[string]*repo{}
	for _, p := range packages {
		parts := strings.Split(p, "/")
		switch {
		case p == manifest.GoToml || strings.HasPrefix(p, manifest.GoToml+"/"):
			continue
		case len(parts) < 3, parts[0] != "github.com" && parts[0] != "gitlab.com" && parts[0] != "codeberg.org":
			unsupported = append(unsupported, p)
			continue
		}
		path := strings.Join(parts[:3], "/")
		if byPath[path] == nil {
			byPath[path] = &repo{path: path}
			repos = append(repos, byPath[path])
		}
		byPath[path].packages = append(byPath[path].packages, p)
	}
	return repos, unsupported
}

type versionInfo struct {
	Version string
	Time    time.Time
	Origin  struct{ Hash string }
}

func (c *client) info(ctx context.Context, mod, query string) (*versionInfo, error) {
	esc, err := module.EscapePath(mod)
	if err != nil {
		return nil, errNotFound
	}
	u := c.proxy + esc + "/@v/" + query + ".info"
	if query == "latest" {
		u = c.proxy + esc + "/@latest"
	}
	b, err := c.get(ctx, u)
	if err != nil {
		return nil, err
	}
	var v versionInfo
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", u, err)
	}
	return &v, nil
}

func (c *client) head(ctx context.Context, mod string) (*versionInfo, string, error) {
	var best *versionInfo
	var branch string
	var last error
	for _, b := range branches {
		v, err := c.info(ctx, mod, b)
		if errors.Is(err, errNotFound) {
			continue
		}
		if err != nil {
			last = err
			continue
		}
		if best == nil || v.Time.After(best.Time) {
			best, branch = v, b
		}
	}
	if best == nil && last != nil {
		return nil, "", last
	}
	if best == nil {
		return nil, "", errNotFound
	}
	return best, branch, nil
}

// requirement inspects a go.mod and returns the required go-toml version, or
// the reason why the module cannot be used.
func requirement(gomod []byte, mod, baseline string) (version, reason string) {
	f, err := modfile.ParseLax("go.mod", gomod, nil)
	if err != nil {
		return "", "go.mod does not parse: " + err.Error()
	}
	if f.Module != nil && f.Module.Mod.Path != mod {
		return "", "live go.mod declares a different path, " + f.Module.Mod.Path
	}
	for _, r := range f.Require {
		if r.Mod.Path != manifest.GoToml {
			continue
		}
		if r.Indirect {
			return "", "requires go-toml/v2 only indirectly"
		}
		if semver.Compare(r.Mod.Version, baseline) > 0 {
			return "", fmt.Sprintf("requires go-toml %s, newer than the baseline %s", r.Mod.Version, baseline)
		}
		return r.Mod.Version, ""
	}
	return "", "live go.mod does not require go-toml/v2"
}

// newerMajor returns the path of a later major version of mod, if any. The
// proxy keeps serving the old path at a stale commit after such a move.
func (c *client) newerMajor(ctx context.Context, mod string) (string, error) {
	prefix, major, ok := module.SplitPathVersion(mod)
	if !ok || strings.HasPrefix(major, ".") {
		return "", nil
	}
	n := 1
	if major != "" {
		if _, err := fmt.Sscanf(major, "/v%d", &n); err != nil {
			return "", err
		}
	}
	// Majors can be skipped, so look a little further than the next one.
	for i := n + 1; i <= n+5; i++ {
		next := fmt.Sprintf("%s/v%d", prefix, i)
		_, err := c.info(ctx, next, "latest")
		if err == nil {
			return next, nil
		}
		if !errors.Is(err, errNotFound) {
			return "", err
		}
	}
	return "", nil
}

// modulePaths lists the possible module paths of the packages, shortest first.
func modulePaths(packages []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range packages {
		parts := strings.Split(p, "/")
		for i := 3; i <= len(parts); i++ {
			if m := strings.Join(parts[:i], "/"); !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i]) < len(out[j]) })
	return out
}

const lookupPrefix = "lookup failed: "

func lookupFailed(e manifest.Exclusion) bool { return strings.HasPrefix(e.Reason, lookupPrefix) }

func inModule(pkg, mod string) bool { return pkg == mod || strings.HasPrefix(pkg, mod+"/") }

// maxPaths bounds the proxy lookups for repositories with a deep tree.
const maxPaths = 12

func (c *client) resolve(ctx context.Context, r *repo, known map[string]bool, baseline string) (ps []manifest.Project, ex []manifest.Exclusion) {
	reject := func(mod, reason string) { ex = append(ex, manifest.Exclusion{Module: mod, Reason: reason}) }
	left := r.packages
	for i, mod := range modulePaths(r.packages) {
		used := false
		for _, p := range left {
			used = used || inModule(p, mod)
		}
		if !used {
			continue
		}
		if i >= maxPaths {
			break
		}
		if !known[mod] {
			v, branch, err := c.head(ctx, mod)
			if errors.Is(err, errNotFound) {
				continue
			}
			if err != nil {
				reject(mod, lookupPrefix+err.Error())
				return ps, ex
			}
			if p, reason := c.check(ctx, mod, v, baseline); reason != "" {
				reject(mod, reason)
			} else {
				p.Branch, p.Stars = branch, r.stars
				ps = append(ps, p)
			}
		}
		// A repository can hold nested modules, so a package claimed by a
		// module without the requirement may still belong to a deeper one.
		if len(ps) > 0 || known[mod] {
			var rest []string
			for _, p := range left {
				if !inModule(p, mod) {
					rest = append(rest, p)
				}
			}
			left = rest
		}
	}
	if len(ps) == 0 && len(ex) == 0 && len(left) > 0 {
		reject(r.path, "no module found on "+strings.Join(branches, ", "))
	}
	return ps, ex
}

func (c *client) check(ctx context.Context, mod string, v *versionInfo, baseline string) (p manifest.Project, reason string) {
	esc, _ := module.EscapePath(mod)
	b, err := c.get(ctx, c.proxy+esc+"/@v/"+v.Version+".mod")
	if err != nil {
		return p, lookupPrefix + err.Error()
	}
	req, reason := requirement(b, mod, baseline)
	if reason != "" {
		return p, reason
	}
	next, err := c.newerMajor(ctx, mod)
	switch {
	case err != nil:
		return p, lookupPrefix + err.Error()
	case next != "":
		return p, "superseded by " + next
	case v.Origin.Hash == "":
		return p, "the module proxy does not report a commit"
	}
	return manifest.Project{Module: mod, Version: v.Version, Commit: v.Origin.Hash, Requires: req}, ""
}

func (c *client) stars(ctx context.Context, path string) int {
	b, err := c.get(ctx, starsURL+url.PathEscape(path))
	if err != nil {
		return 0
	}
	var v struct{ StarsCount int }
	if json.Unmarshal(b, &v) != nil {
		return 0
	}
	return v.StarsCount
}

func parallel[T any](n int, items []T, f func(T)) {
	var wg sync.WaitGroup
	ch := make(chan T)
	for range n {
		wg.Go(func() {
			for it := range ch {
				f(it)
			}
		})
	}
	for _, it := range items {
		ch <- it
	}
	close(ch)
	wg.Wait()
}

// Run discovers modules and returns a manifest in which every module that was
// looked at is either a project or an exclusion with a reason.
func Run(ctx context.Context, o Options) (*manifest.Manifest, error) {
	c := &client{http: &http.Client{Timeout: 60 * time.Second}, proxy: proxyURL}
	page, err := c.get(ctx, importersURL)
	if err != nil {
		return nil, fmt.Errorf("listing importers: %w", err)
	}
	packages := parseImporters(page)
	if len(packages) == 0 {
		return nil, errors.New("pkg.go.dev returned no importers; its page layout may have changed")
	}
	repos, unsupported := groupRepos(packages)
	_, _ = fmt.Fprintf(o.Log, "%d importing packages in %d repositories; %d packages on unsupported hosts\n",
		len(packages), len(repos), len(unsupported))

	parallel(24, repos, func(r *repo) { r.stars = c.stars(ctx, r.path) })
	sort.SliceStable(repos, func(i, j int) bool { return repos[i].stars > repos[j].stars })
	if o.MaxRepos > 0 && len(repos) > o.MaxRepos {
		repos = repos[:o.MaxRepos]
	}

	m := &manifest.Manifest{}
	known := map[string]bool{}
	if o.Base != nil {
		m.Projects = append(m.Projects, o.Base.Projects...)
		m.Excluded = append(m.Excluded, o.Base.Excluded...)
		for _, p := range m.Projects {
			known[p.Module] = true
		}
		for _, e := range m.Excluded {
			known[e.Module] = true
		}
	}

	var mu sync.Mutex
	var found []manifest.Project
	var again []*repo
	look := func(last bool) func(*repo) {
		return func(r *repo) {
			ps, ex := c.resolve(ctx, r, known, o.Baseline)
			mu.Lock()
			defer mu.Unlock()
			if !last && slices.ContainsFunc(ex, lookupFailed) {
				again = append(again, r)
				return
			}
			found = append(found, ps...)
			m.Excluded = append(m.Excluded, ex...)
		}
	}
	parallel(16, repos, look(false))
	// The proxy fails under load, and by now it has had time to fetch the
	// modules it did not have.
	_, _ = fmt.Fprintf(o.Log, "looking again at %d repositories whose lookup failed\n", len(again))
	parallel(2, again, look(true))
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].Stars != found[j].Stars {
			return found[i].Stars > found[j].Stars
		}
		return found[i].Module < found[j].Module
	})
	for _, p := range found {
		if len(m.Projects) < o.Limit {
			m.Projects = append(m.Projects, p)
			continue
		}
		m.Excluded = append(m.Excluded, manifest.Exclusion{
			Module: p.Module,
			Reason: fmt.Sprintf("eligible, but the sample is limited to %d projects", o.Limit),
		})
	}
	sort.SliceStable(m.Excluded, func(i, j int) bool { return m.Excluded[i].Module < m.Excluded[j].Module })
	return m, m.Validate()
}

// Commit returns the commit of a released go-toml version.
func Commit(ctx context.Context, version string) (string, error) {
	c := &client{http: &http.Client{Timeout: 60 * time.Second}, proxy: proxyURL}
	v, err := c.info(ctx, manifest.GoToml, version)
	if err != nil {
		return "", fmt.Errorf("go-toml %s: %w", version, err)
	}
	return v.Origin.Hash, nil
}
