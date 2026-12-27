package triage

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/crater/internal/runner"
)

// repository reads the go-toml library next to Crater.
func repository(t *testing.T) files {
	t.Helper()
	root := filepath.Join("..", "..", "..")
	out := files{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if d.IsDir() {
			if rel == ".git" || rel == "crater" {
				return filepath.SkipDir
			}
			return nil
		}
		b, err := os.ReadFile(p)
		out[filepath.ToSlash(rel)] = b
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func unpack(t *testing.T, f files) string {
	t.Helper()
	dir := t.TempDir()
	for n, b := range f {
		p := filepath.Join(dir, n)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestInstrumentedCopyPassesItsTests(t *testing.T) {
	f, err := instrument(repository(t))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(context.Background(), "go", "test", "-run", "Example|TestMarshal|TestUnmarshal|TestDecoder|TestEncoder", ".")
	cmd.Dir = unpack(t, f)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestBisect(t *testing.T) {
	for n := 1; n < 9; n++ {
		for first := range n {
			got, err := bisect(n, func(i int) (bool, error) { return i >= first, nil })
			if err != nil || got != first {
				t.Errorf("n=%d: got %d, want %d (%v)", n, got, first, err)
			}
		}
	}
}

func TestDiffering(t *testing.T) {
	rec := func(doc, result string) *record { return &record{CraterOp: "decode", Doc: doc, Result: result} }
	before := []*record{rec("a", "1"), rec("b", "1"), rec("c", "1"), rec("c", "2")}
	after := []*record{rec("a", "1"), rec("b", "2"), rec("b", "2"), rec("c", "2"), rec("new", "1")}
	got := differing(before, after)
	if len(got) != 1 || got[0].Doc != "b" {
		t.Errorf("got %+v", got)
	}
}

// local runs programs directly: here they contain no downstream code.
func local(t *testing.T) func(context.Context, []byte, ...string) (string, error) {
	t.Helper()
	return func(_ context.Context, tar []byte, _ ...string) (string, error) {
		f, err := untar(tar)
		if err != nil {
			return "", err
		}
		cmd := exec.CommandContext(context.Background(), "go", "run", ".")
		cmd.Dir = unpack(t, f)
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Log(stderr.String())
		}
		return string(out), err
	}
}

// change returns lib with one replacement in a file.
func change(t *testing.T, lib files, name, from, to string) files {
	t.Helper()
	out := files{}
	for n, b := range lib {
		out[n] = b
	}
	if bytes.Count(lib[name], []byte(from)) != 1 {
		t.Fatalf("%s: %q must appear once", name, from)
	}
	out[name] = bytes.Replace(lib[name], []byte(from), []byte(to), 1)
	return out
}

func TestReadableTags(t *testing.T) {
	got := readableTags("type T struct {\n\tA string \"toml:\\\"a,omitempty\\\"\"\n\tB int\n}")
	if want := "type T struct {\n\tA string `toml:\"a,omitempty\"`\n\tB int\n}"; got != want {
		t.Errorf("got %s", got)
	}
}

func TestReproduce(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles programs")
	}
	download := exec.CommandContext(context.Background(), "go", "mod", "download", runner.Oracle+"@"+runner.OracleVersion)
	if out, err := download.CombinedOutput(); err != nil {
		t.Skipf("cannot download the oracle: %s", out)
	}
	lib := library(repository(t))
	tr := &Triager{Program: local(t)}
	noise := "title = \"x\"\n[server]\nhost = \"h\"\nports = [1, 2]\n[other]\na = 1\nb = 1.5\n"

	t.Run("decode", func(t *testing.T) {
		t.Parallel()
		// Reuses the slice of the target, so that old elements shine through.
		bad := change(t, lib, "unmarshaler.go", "slice := reflect.MakeSlice(v.Type(), count, count)",
			"slice := reflect.MakeSlice(v.Type(), count, count)\n\t\tif v.Cap() >= count && !v.IsNil() {\n\t\t\tslice = v.Slice(0, count)\n\t\t}")
		r := &record{
			CraterOp: "decode", Doc: noise + "[[unused]]\nx = 1\n", Type: "T0_Config", Options: map[string]string{},
			Defs: []string{
				"type T0_Config struct {\n\tTitle string \"toml:\\\"title\\\"\"\n" +
					"\tItems []T1_Item \"toml:\\\"items\\\"\"\n\tServer T2_Server \"toml:\\\"server\\\"\"\n}",
				"type T1_Item struct {\n\tA int\n\tB int\n}",
				"type T2_Server struct {\n\tHost string \"toml:\\\"host\\\"\"\n\tPorts []int \"toml:\\\"ports\\\"\"\n}",
			},
			Value: "T0_Config{Items: []T1_Item{T1_Item{A: int(1), B: int(2)}, T1_Item{A: int(5)}}, Title: \"old\"}",
		}
		r.Doc = "items = [{A = 3}]\n" + noise
		rep, res, a, err := tr.reproduce(context.Background(), r, lib, bad)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s\nbefore: %s\nafter: %s", rep.Program, rep.Before, rep.After)
		if strings.Contains(a.doc, "server") || strings.Contains(rep.Program, "T2_Server") || strings.Contains(rep.Program, "old") {
			t.Errorf("not reduced:\n%s", rep.Program)
		}
		if v, why := judge(a, res); v != Unclear {
			t.Errorf("verdict %s: %v", v, why)
		}
	})

	t.Run("encode", func(t *testing.T) {
		t.Parallel()
		bad := change(t, lib, "marshaler.go", "func (e *encoderState) appendString(b []byte, s string) []byte {",
			"func (e *encoderState) appendString(b []byte, s string) []byte {\n\tif s == \"it's\" {\n\t\treturn append(b, \"'it's'\"...)\n\t}")
		r := &record{
			CraterOp: "encode", Type: "map[string]any", Options: map[string]string{"indentSymbol": `"  "`},
			Value: `map[string]any{"a": int64(1), "b": map[string]any{"c": []any{"x", "it's"}, "d": true}}`,
		}
		rep, res, a, err := tr.reproduce(context.Background(), r, lib, bad)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s\nbefore: %s\nafter: %s", rep.Program, rep.Before, rep.After)
		if strings.Contains(rep.Program, `"d"`) || strings.Contains(rep.Program, `"x"`) {
			t.Errorf("not reduced:\n%s", rep.Program)
		}
		if v, why := judge(a, res); v != Bug {
			t.Errorf("verdict %s: %v", v, why)
		}
	})
}
