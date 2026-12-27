# Crater for go-toml

Crater tests a go-toml commit against real projects that depend on
`github.com/pelletier/go-toml/v2`, and reports what the commit breaks. It is
named after Rust's tool of the same purpose.

It is a separate Go module, so go-toml itself gains no dependencies.

## Usage

Crater needs Go, Git, and a running Docker daemon.

```bash
cd crater
go run . run -manifest manifest.json -candidate my-branch
open crater-out/index.html
```

The exit status is 0 without regressions, 1 with regressions, and 2 if the run
failed. An interrupted run continues where it stopped when started again.

| Command    | What it does                                                             |
| ---------- | ------------------------------------------------------------------------ |
| `discover` | Finds modules that require go-toml/v2 and writes a manifest              |
| `fetch`    | Downloads the projects and their dependencies                            |
| `run`      | Tests, classifies, triages and reports. Fetches what is missing          |
| `triage`   | Triages the regressions of an existing `results.json` again              |
| `report`   | Renders an existing `results.json` again                                 |
| `clean`    | Removes Crater's containers, volumes and cached results                  |

Behind a proxy that re-signs TLS, pass its public certificates with `-ca` or
`CRATER_CA`.

## How it works

1. `discover` lists the importers on pkg.go.dev, finds their modules through the
   Go module proxy, and reads each `go.mod` at the head of the default branch.
   The proxy does not say which branch that is, so Crater takes the most recent
   commit of `main`, `master`, `develop` and `dev`. Every module that it looks at
   ends up in the manifest, either pinned to a commit or excluded with a reason.
2. The tests of the packages that import go-toml, and of the packages of the
   same module that depend on those, run three times with the latest release.
3. They run again with a `replace` directive that points to the candidate.
   Packages with changed results run three more times.
4. Results are compared test by test:

   | Class               | Meaning                                                         |
   | ------------------- | --------------------------------------------------------------- |
   | regression          | Passes in every baseline run, fails in every candidate run      |
   | fixed               | The opposite                                                    |
   | flaky               | Different results with the same go-toml                         |
   | already broken      | Fails in every baseline run                                     |
   | build failure       | Never compiled                                                  |
   | environment failure | Already broken, and the output points to the container's limits |
   | timeout             | Never finished                                                  |

   A project that stops compiling, or stops finishing, is a regression.
5. For each regression, triage bisects the go-toml commits since the release.
   It then runs the test with copies of go-toml that log their calls, picks a
   call whose result changed, and reduces its input to a standalone program. The
   verdict compares both behaviors with those of BurntSushi/toml. It is
   "unclear" unless that comparison settles the question.

## Isolation

Downstream code is untrusted. It runs as an unprivileged user in containers
without network, capabilities, credentials or host mounts, on a read-only root
file system, and with limits on CPU, memory, processes, time and output. Only
the download step has network access, and it does not compile or run anything.
Each project has its own build cache, and the shared module cache is read-only
during tests. Containers share the host's kernel, so use a disposable machine if
that is not enough.

Crater never writes to GitHub.

## Limits

- Module downloads omit symlinks, nested modules and executable bits. Tests that
  need them are reported as broken in the baseline.
- Results are cached by project commit and go-toml commit, and by everything else
  that can change them: image, limits, packages. Uncommitted changes to go-toml
  are refused.
- Triage cannot isolate a call when the test uses the `unstable` package directly,
  or when the types involved have their own marshaling methods.
