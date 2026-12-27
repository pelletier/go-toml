package triage

import (
	"archive/tar"
	"bytes"
	"embed"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"path"
	"sort"
	"strings"
	"text/template"

	"github.com/pelletier/go-toml/crater/internal/manifest"
)

//go:embed templates/*.tmpl
var templateFS embed.FS

var templates = template.Must(template.ParseFS(templateFS, "templates/*.tmpl"))

// basePath is the import path given to the older go-toml, so that a single
// program can link both.
const basePath = "crater.invalid/base"

type files map[string][]byte

func untar(b []byte) (files, error) {
	out := files{}
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if out[h.Name], err = io.ReadAll(tr); err != nil {
			return nil, err
		}
	}
}

func (f files) tar() []byte {
	names := make([]string, 0, len(f))
	for n := range f {
		names = append(names, n)
	}
	sort.Strings(names)
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, n := range names {
		// Writing to a buffer cannot fail, and the sizes match.
		_ = tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(f[n]))})
		_, _ = tw.Write(f[n])
	}
	_ = tw.Close()
	return b.Bytes()
}

// library keeps only the files needed to import go-toml.
func library(all files) files {
	out := files{}
	for n, b := range all {
		dir := strings.Split(n, "/")[0]
		switch {
		case dir == "cmd", dir == "ossfuzz", dir == "crater", dir == "benchmark", strings.Contains(n, "testdata/"),
			strings.HasSuffix(n, "_test.go"), !strings.HasSuffix(n, ".go") && n != "go.mod":
		default:
			out[n] = b
		}
	}
	return out
}

// renameModule returns a copy of go-toml with another import path.
func renameModule(lib files, to string) files {
	out := files{}
	for n, b := range lib {
		out[n] = bytes.ReplaceAll(b, []byte(manifest.GoToml), []byte(to))
	}
	return out
}

var traced = map[string]string{
	"Unmarshal": "craterOriginalUnmarshal", "Marshal": "craterOriginalMarshal",
	"Decoder.Decode": "craterOriginalDecode", "Encoder.Encode": "craterOriginalEncode",
}

// instrument returns a copy of go-toml that logs its calls.
func instrument(all files) (files, error) {
	out := files{}
	found := 0
	for n, b := range all {
		out[n] = b
		if path.Dir(n) != "." || !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, n, b, 0)
		if err != nil {
			return nil, err
		}
		type edit struct {
			at, end int
			to      string
		}
		var edits []edit
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if to := traced[receiver(fd)+fd.Name.Name]; to != "" {
				edits = append(edits, edit{fset.Position(fd.Name.Pos()).Offset, fset.Position(fd.Name.End()).Offset, to})
			}
		}
		found += len(edits)
		for i := len(edits) - 1; i >= 0; i-- {
			e := edits[i]
			b = append(append(append([]byte{}, b[:e.at]...), e.to...), b[e.end:]...)
		}
		out[n] = b
	}
	if found != len(traced) {
		return nil, fmt.Errorf("found %d of the %d functions to trace", found, len(traced))
	}
	trace, err := templateFS.ReadFile("templates/trace.go.tmpl")
	if err != nil {
		return nil, err
	}
	out["crater_trace.go"], out["crater_render.go"] = trace, renderer("toml")
	return out, nil
}

func receiver(fd *ast.FuncDecl) string {
	if fd.Recv == nil {
		return ""
	}
	if s, ok := fd.Recv.List[0].Type.(*ast.StarExpr); ok {
		if id, ok := s.X.(*ast.Ident); ok {
			return id.Name + "."
		}
	}
	return "?."
}

func renderer(pkg string) []byte {
	b, err := templateFS.ReadFile("templates/render.go.tmpl")
	if err != nil {
		panic(err) // embedded
	}
	return bytes.Replace(b, []byte("PACKAGE"), []byte(pkg), 1)
}

func execute(name string, data any) ([]byte, error) {
	var b bytes.Buffer
	err := templates.ExecuteTemplate(&b, name, data)
	return b.Bytes(), err
}
