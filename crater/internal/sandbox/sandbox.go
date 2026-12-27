// Package sandbox runs untrusted code in locked-down Docker containers.
package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// label marks every container and volume created by Crater.
const label = "go-toml-crater"

// Limits bound the resources of one container.
type Limits struct {
	CPUs    string        `json:"cpus"`
	Memory  string        `json:"memory"`
	PIDs    int           `json:"pids"`
	Timeout time.Duration `json:"timeout"`
	// Output is the number of bytes read from the container before it is
	// killed, so that a runaway test cannot fill the host's disk.
	Output int64 `json:"output"`
}

// DefaultLimits are used unless flags override them.
var DefaultLimits = Limits{CPUs: "2", Memory: "5g", PIDs: 2048, Timeout: 10 * time.Minute, Output: 512 << 20}

// Mount attaches a named Docker volume. Host paths are never mounted.
type Mount struct {
	Volume   string
	Path     string
	ReadOnly bool
}

// Spec describes one container run.
type Spec struct {
	Image   string
	Script  string   // run with sh -c
	Args    []string // positional arguments of Script
	Mounts  []Mount
	Network bool // only ever set for steps that do not run downstream code
	Stdin   io.Reader
	Stdout  io.Writer
	Limits  Limits
}

// Outcome is how a container ended.
type Outcome struct {
	ExitCode int
	Killed   string // "timeout" or "output" when Crater stopped the container
	Stderr   string // the last part of the error output
	Duration time.Duration
}

func dockerArgs(s *Spec, name string) ([]string, error) {
	args := []string{
		"run", "--rm", "--init", "--interactive", "--name", name, "--label", label,
		"--user", "1000:1000", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--read-only", "--tmpfs", "/tmp:exec,size=1g", "--log-driver", "none",
		"--cpus", s.Limits.CPUs, "--memory", s.Limits.Memory, "--memory-swap", s.Limits.Memory,
		"--pids-limit", strconv.Itoa(s.Limits.PIDs), "--ulimit", "fsize=4294967296", "--ulimit", "core=0",
		// Scratch space that disappears with the container.
		"--mount", "type=volume,dst=/work",
	}
	if !s.Network {
		args = append(args, "--network", "none")
	}
	for _, m := range s.Mounts {
		if strings.ContainsAny(m.Volume, "/\\,:") || m.Volume == "" {
			return nil, fmt.Errorf("refusing to mount %q: not a volume name", m.Volume)
		}
		v := "type=volume,src=" + m.Volume + ",dst=" + m.Path
		if m.ReadOnly {
			v += ",readonly"
		}
		args = append(args, "--mount", v)
	}
	args = append(args, s.Image, "sh", "-c", s.Script, "crater")
	return append(args, s.Args...), nil
}

type limitWriter struct {
	w        io.Writer
	left     int64
	exceeded func()
}

func (l *limitWriter) Write(p []byte) (int, error) {
	l.left -= int64(len(p))
	if l.left < 0 {
		l.exceeded()
		return 0, errors.New("output limit exceeded")
	}
	return l.w.Write(p)
}

// tail keeps the end of what is written to it.
type tail struct{ b []byte }

const tailSize = 16 << 10

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > tailSize {
		t.b = append([]byte(nil), t.b[len(t.b)-tailSize:]...)
	}
	return len(p), nil
}

// Run executes a container and waits for it. The error is reserved for
// failures of Docker itself; a failing script is reported in the Outcome.
func Run(ctx context.Context, s *Spec) (*Outcome, error) {
	id := make([]byte, 8)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	name := "crater-" + hex.EncodeToString(id)
	args, err := dockerArgs(s, name)
	if err != nil {
		return nil, err
	}

	o := &Outcome{}
	runCtx, cancel := context.WithTimeout(ctx, s.Limits.Timeout)
	defer cancel()
	tooMuch := false
	stderr := &tail{}
	cmd := exec.CommandContext(runCtx, "docker", args...) //nolint:gosec // arguments are built above
	cmd.Stdin = s.Stdin
	if s.Stdout != nil {
		cmd.Stdout = &limitWriter{w: s.Stdout, left: s.Limits.Output, exceeded: func() { tooMuch = true; cancel() }}
	}
	cmd.Stderr = stderr
	cmd.WaitDelay = 5 * time.Second
	cmd.Cancel = func() error {
		// Killing the client does not stop the container.
		_ = exec.Command("docker", "kill", name).Run() //nolint:gosec,noctx // must run after cancellation
		return cmd.Process.Kill()
	}
	start := time.Now()
	err = cmd.Run()
	o.Duration = time.Since(start)
	o.Stderr = string(stderr.b)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	switch {
	case tooMuch:
		o.Killed = "output"
		return o, nil
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		o.Killed = "timeout"
		return o, nil
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return nil, fmt.Errorf("docker run: %w", err)
	}
	o.ExitCode = cmd.ProcessState.ExitCode()
	if o.ExitCode == 125 { // the code docker uses for its own failures
		return nil, fmt.Errorf("docker run: %s", strings.TrimSpace(o.Stderr))
	}
	return o, nil
}

func docker(ctx context.Context, stdin io.Reader, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// VolumeExists reports whether a volume exists.
func VolumeExists(ctx context.Context, name string) bool {
	_, err := docker(ctx, nil, "volume", "inspect", name)
	return err == nil
}

// CreateVolume creates a volume if it does not exist.
func CreateVolume(ctx context.Context, name string) error {
	_, err := docker(ctx, nil, "volume", "create", "--label", label, name)
	return err
}

// RemoveVolume deletes a volume if it exists.
func RemoveVolume(ctx context.Context, name string) error {
	_, err := docker(ctx, nil, "volume", "rm", "--force", name)
	return err
}

// Clean removes every container, and every volume, that Crater created.
func Clean(ctx context.Context) error {
	for _, kind := range [][3]string{{"ps", "--all", "rm"}, {"volume", "ls", "volume"}} {
		args := []string{kind[0], kind[1], "--quiet", "--filter", "label=" + label}
		ids, err := docker(ctx, nil, args...)
		if err != nil {
			return err
		}
		if ids == "" {
			continue
		}
		rm := []string{"rm", "--force"}
		if kind[2] == "volume" {
			rm = []string{"volume", "rm", "--force"}
		}
		if _, err := docker(ctx, nil, append(rm, strings.Fields(ids)...)...); err != nil {
			return err
		}
	}
	return nil
}

// dockerfile holds no credentials. The user and git identity exist because
// many test suites look them up.
const dockerfile = `FROM %s
RUN useradd --uid 1000 --create-home crater \
 && mkdir /work /src /cache /mod /toml && chown crater:crater /work /src /cache /mod /toml
ENV HOME=/work/home TMPDIR=/work/tmp GOPATH=/work/go GOMODCACHE=/mod GOCACHE=/cache \
 GOTOOLCHAIN=local GOWORK=off GOFLAGS=-mod=mod GOTELEMETRY=off \
 GIT_AUTHOR_NAME=crater GIT_AUTHOR_EMAIL=crater@example.invalid \
 GIT_COMMITTER_NAME=crater GIT_COMMITTER_EMAIL=crater@example.invalid
USER crater
WORKDIR /work
`

// Images are the containers' images.
type Images struct {
	Test  string // runs downstream code
	Fetch string // same, plus an optional extra certificate authority
	// Key identifies what a test result depends on in the image.
	Key string
}

// BuildImages builds the images from a Go base image. caFile, if not empty,
// holds the public certificates needed to reach the module proxy.
func BuildImages(ctx context.Context, base, caFile string) (*Images, error) {
	if _, err := docker(ctx, nil, "image", "inspect", base); err != nil {
		if _, err := docker(ctx, nil, "pull", "--quiet", base); err != nil {
			return nil, err
		}
	}
	digest, err := docker(ctx, nil, "image", "inspect", "--format", "{{.Id}}", base)
	if err != nil {
		return nil, err
	}
	file := fmt.Sprintf(dockerfile, base)
	im := &Images{Test: "crater-test", Fetch: "crater-test", Key: digest + "\n" + file}
	if _, err := docker(ctx, strings.NewReader(file), "build", "--quiet", "--tag", im.Test, "-"); err != nil {
		return nil, err
	}
	if caFile == "" {
		return im, nil
	}
	ca, err := os.ReadFile(caFile)
	if err != nil {
		return nil, err
	}
	if bytes.Contains(ca, []byte("PRIVATE KEY")) {
		return nil, fmt.Errorf("%s contains a private key", caFile)
	}
	dir, err := os.MkdirTemp("", "crater-image-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := os.WriteFile(dir+"/ca.crt", ca, 0o600); err != nil {
		return nil, err
	}
	fetch := "FROM crater-test\nCOPY --chmod=644 ca.crt /etc/ssl/certs/ca-certificates.crt\n"
	if err := os.WriteFile(dir+"/Dockerfile", []byte(fetch), 0o600); err != nil {
		return nil, err
	}
	im.Fetch = "crater-fetch"
	_, err = docker(ctx, nil, "build", "--quiet", "--tag", im.Fetch, dir)
	return im, err
}
