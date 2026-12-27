package triage

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/format"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/crater/internal/manifest"
	"github.com/pelletier/go-toml/crater/internal/runner"
)

// record is a call logged by the instrumented go-toml.
type record struct {
	CraterOp string
	Options  map[string]string
	Doc      string
	Type     string
	Defs     []string
	Imports  []string
	Value    string
	Result   string
	Opaque   []string
	Caller   string
}

func (r *record) key() string {
	b, _ := json.Marshal([]any{r.CraterOp, r.Options, r.Doc, r.Type, r.Defs, r.Value})
	return string(b)
}

func parseTrace(b []byte) []*record {
	var out []*record
	br := bufio.NewReader(bytes.NewReader(b))
	for {
		line, err := br.ReadBytes('\n')
		var r record
		if json.Unmarshal(line, &r) == nil && r.CraterOp != "" {
			out = append(out, &r)
		}
		if err != nil {
			return out
		}
	}
}

// differing returns the calls that were made with the same input before and
// after, but never gave the same result. Each input is returned once.
func differing(before, after []*record) []*record {
	old := map[string][]string{}
	for _, r := range before {
		old[r.key()] = append(old[r.key()], r.Result)
	}
	var out []*record
	seen := map[string]bool{}
next:
	for _, r := range after {
		k := r.key()
		if len(old[k]) == 0 || seen[k] {
			continue
		}
		seen[k] = true
		for _, res := range old[k] {
			if res == r.Result {
				continue next
			}
		}
		out = append(out, r)
	}
	return out
}

// Repro is a standalone program that shows a behavior change.
type Repro struct {
	Program string `json:"program"`
	Before  string `json:"before"` // its output with the older go-toml
	After   string `json:"after"`
	Caller  string `json:"caller"` // the downstream call it was reduced from
	Lost    string `json:"lost,omitempty"`
}

// result is the output of main.go.tmpl.
type result struct {
	Reproduced            bool
	Doc, Value            string
	Before, After, Oracle side
	HasOracle             bool
}

type side struct {
	Out    string
	Failed bool
	Parsed string
	Valid  bool
}

// attempt is one way of turning a record into a program.
type attempt struct {
	decode  bool
	doc     string
	typ     string
	value   string
	defs    []string
	imports []string
	options map[string]string
	prior   bool // decode: the difference depends on what the target held
}

var setters = map[string]string{
	"strict": "DisallowUnknownFields()", "unmarshalerInterface": "EnableUnmarshalerInterface()",
	"tablesInline": "SetTablesInline(true)", "arraysMultiline": "SetArraysMultiline(true)",
	"indentTables": "SetIndentTables(true)", "indentSymbol": "SetIndentSymbol(%s)",
	"marshalJSONNumbers": "SetMarshalJSONNumbers(true)", "omitEmptySuperTables": "SetOmitEmptySuperTables(true)",
	"marshalerInterface": "EnableMarshalerInterface()",
}

func (a *attempt) setters() []string {
	var out []string
	for k, v := range a.options {
		s, ok := setters[k]
		if !ok || k == "indentSymbol" && v == `"  "` {
			continue
		}
		out = append(out, strings.ReplaceAll(s, "%s", v))
	}
	sort.Strings(out)
	return out
}

func zero(typ string) string { return "*new(" + typ + ")" }

func attempts(r *record) []*attempt {
	if r.CraterOp == "encode" {
		return []*attempt{{typ: r.Type, value: r.Value, defs: r.Defs, imports: r.Imports, options: r.Options}}
	}
	loose := map[string]string{}
	for k, v := range r.Options {
		if k != "strict" && k != "unmarshalerInterface" {
			loose[k] = v
		}
	}
	out := []*attempt{
		{decode: true, doc: r.Doc, typ: "map[string]any", value: zero("map[string]any"), options: loose},
		{decode: true, doc: r.Doc, typ: r.Type, value: zero(r.Type), defs: r.Defs, imports: r.Imports, options: r.Options},
	}
	return append(out, &attempt{
		decode: true, doc: r.Doc, typ: r.Type, value: r.Value, defs: r.Defs, imports: r.Imports, options: r.Options, prior: true,
	})
}

// usedImports drops imports that the remaining source does not mention.
func (a *attempt) usedImports() []string {
	src := a.typ + "\n" + a.value + "\n" + strings.Join(a.defs, "\n")
	var out []string
	for _, i := range a.imports {
		if strings.Contains(src, i[strings.LastIndexByte(i, '/')+1:]+".") {
			out = append(out, i)
		}
	}
	sort.Strings(out)
	return out
}

func (t *Triager) compare(ctx context.Context, a *attempt, before, after files) (*result, error) {
	oracle := !strings.Contains(a.typ+a.value+strings.Join(a.defs, " "), "toml.")
	prog := files{}
	for n, b := range renameModule(before, basePath) {
		prog["base/"+n] = b
	}
	for n, b := range after {
		prog["cand/"+n] = b
	}
	gomod := fmt.Sprintf("module repro\n\ngo 1.24\n\nrequire (\n\t%s v0.0.0\n\t%s v2.99.0\n\t%s %s\n)\n\n"+
		"replace (\n\t%[1]s => ./base\n\t%[2]s => ./cand\n)\n",
		basePath, manifest.GoToml, runner.Oracle, runner.OracleVersion)
	prog["go.mod"] = []byte(gomod)
	cases := []struct {
		pkg, toml string
	}{{"before", basePath}, {"after", manifest.GoToml}, {"oracle", runner.Oracle}}
	for _, c := range cases {
		isOracle := c.pkg == "oracle"
		if isOracle && !oracle {
			continue
		}
		data := map[string]any{
			"Package": c.pkg, "Toml": c.toml, "UseToml": !isOracle, "Oracle": isOracle, "Imports": extra(a.usedImports()),
			"Defs": a.defs, "Type": a.typ, "Value": a.value,
		}
		if !isOracle && a.decode {
			data["DecodeOptions"] = a.setters()
		} else if !isOracle {
			data["EncodeOptions"] = a.setters()
		}
		src, err := execute("case.go.tmpl", data)
		if err != nil {
			return nil, err
		}
		prog[c.pkg+"/case.go"], prog[c.pkg+"/render.go"] = src, renderer(c.pkg)
	}
	var err error
	if prog["main.go"], err = execute("main.go.tmpl", map[string]any{"Decode": a.decode, "Doc": a.doc, "Oracle": oracle}); err != nil {
		return nil, err
	}
	if prog["shrink.go"], err = templateFS.ReadFile("templates/shrink.go.tmpl"); err != nil {
		return nil, err
	}
	out, err := t.Program(ctx, prog.tar())
	if err != nil {
		return nil, err
	}
	var res result
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		return nil, fmt.Errorf("reading the comparison: %w", err)
	}
	return &res, nil
}

// extra drops the imports that case.go.tmpl always has.
func extra(imports []string) []string {
	var out []string
	for _, i := range imports {
		if i != "bytes" && i != "fmt" && i != "reflect" && i != "strings" {
			out = append(out, i)
		}
	}
	return out
}

var fieldRE = regexp.MustCompile("^\t+(\\w+) [^{]*$")

// prune removes the struct fields that the input does not mention, and then
// the types that nothing refers to.
func (a *attempt) prune() *attempt {
	p := *a
	mentions := func(line, name string) bool {
		if !a.decode {
			return strings.Contains(a.value, name+": ")
		}
		doc := strings.ToLower(a.doc + a.value)
		if m := regexp.MustCompile(`toml:\\"([^,\\]+)`).FindStringSubmatch(line); m != nil {
			return strings.Contains(doc, strings.ToLower(m[1]))
		}
		return strings.Contains(doc, strings.ToLower(name))
	}
	filter := func(s string) string {
		var out []string
		for _, line := range strings.Split(s, "\n") {
			if m := fieldRE.FindStringSubmatch(line); m == nil || mentions(line, m[1]) {
				out = append(out, line)
			}
		}
		return strings.Join(out, "\n")
	}
	p.typ = filter(a.typ)
	var defs []string
	for _, d := range a.defs {
		defs = append(defs, filter(d))
	}
	for changed := true; changed; {
		changed = false
		for i, d := range defs {
			name := strings.Fields(d)[1]
			rest := p.typ + "\n" + p.value + "\n" + strings.Join(append(append([]string{}, defs[:i]...), defs[i+1:]...), "\n")
			if !regexp.MustCompile(`\b` + name + `\b`).MatchString(rest) {
				defs, changed = append(defs[:i:i], defs[i+1:]...), true
				break
			}
		}
	}
	p.defs = defs
	return &p
}

// reproduce turns a logged call into the smallest program that still shows the
// difference.
func (t *Triager) reproduce(ctx context.Context, r *record, before, after files) (*Repro, *result, *attempt, error) {
	var problem error
	for _, a := range attempts(r) {
		res, err := t.compare(ctx, a, before, after)
		if ctx.Err() != nil {
			return nil, nil, nil, ctx.Err()
		}
		if err != nil {
			problem = err
			continue
		}
		if !res.Reproduced {
			continue
		}
		small := *a
		small.doc = res.Doc
		if !a.decode || a.prior {
			small.value = res.Value
		}
		// The second run also lets the oracle see the reduced input.
		done := false
		for _, s := range []*attempt{small.prune(), &small} {
			if again, err := t.compare(ctx, s, before, after); err == nil && again.Reproduced {
				small, res, done = *s, again, true
				break
			}
		}
		if !done {
			problem = errors.New("the reduced input no longer shows the difference")
			continue
		}
		rep := &Repro{Program: standalone(&small), Caller: r.Caller, Lost: strings.Join(r.Opaque, ", ")}
		if rep.Before, err = t.runStandalone(ctx, rep.Program, before); err != nil {
			return nil, nil, nil, err
		}
		if rep.After, err = t.runStandalone(ctx, rep.Program, after); err != nil {
			return nil, nil, nil, err
		}
		if rep.Before == rep.After {
			problem = errors.New("the standalone program prints the same with both versions")
			continue
		}
		return rep, res, &small, nil
	}
	if problem == nil {
		problem = errors.New("the call does not behave differently outside of the test")
		if len(r.Opaque) > 0 {
			problem = fmt.Errorf("%w; it involves %s", problem, strings.Join(r.Opaque, ", "))
		}
	}
	return nil, nil, nil, problem
}

func quote(s string) string {
	if strings.Contains(s, "\n") && !strings.ContainsAny(s, "`\r\x00") {
		return "`" + s + "`"
	}
	return fmt.Sprintf("%q", s)
}

var tagRE = regexp.MustCompile(`(?m) ("(?:[^"\\\n]|\\.)*")$`)

// readableTags writes struct tags the way people do.
func readableTags(def string) string {
	return tagRE.ReplaceAllStringFunc(def, func(m string) string {
		s, err := strconv.Unquote(m[1:])
		if err != nil || strings.ContainsAny(s, "`\n") {
			return m
		}
		return " `" + s + "`"
	})
}

func standalone(a *attempt) string {
	var b strings.Builder
	imports := append([]string{"fmt"}, extra(a.usedImports())...)
	if a.decode {
		imports = append(imports, "encoding/json", "strings")
	} else {
		imports = append(imports, "bytes")
	}
	sort.Strings(imports)
	b.WriteString("package main\n\nimport (\n")
	for _, i := range imports {
		fmt.Fprintf(&b, "\t%q\n", i)
	}
	fmt.Fprintf(&b, "\n\t%q\n)\n\n", manifest.GoToml)
	for _, d := range a.defs {
		b.WriteString(readableTags(d) + "\n\n")
	}
	if strings.Contains(a.value, "ptr[") {
		b.WriteString("func ptr[T any](v T) *T { return &v }\n\n")
	}
	b.WriteString("func main() {\n")
	if a.decode {
		fmt.Fprintf(&b, "const doc = %s\n\nvar v %s", quote(a.doc), a.typ)
		if a.value != zero(a.typ) {
			b.WriteString(" = " + a.value)
		}
		b.WriteString("\nd := toml.NewDecoder(strings.NewReader(doc))\n")
		for _, s := range a.setters() {
			b.WriteString("d." + s + "\n")
		}
		b.WriteString("err := d.Decode(&v)\nout, _ := json.Marshal(v)\nfmt.Printf(\"%T %s\\nerror: %v\\n\", v, out, err)\n")
	} else {
		fmt.Fprintf(&b, "var v %s = %s\n\nvar out bytes.Buffer\nenc := toml.NewEncoder(&out)\n", a.typ, a.value)
		for _, s := range a.setters() {
			b.WriteString("enc." + s + "\n")
		}
		b.WriteString("err := enc.Encode(v)\nfmt.Printf(\"%s\\nerror: %v\\n\", out.String(), err)\n")
	}
	b.WriteString("}\n")
	src, err := format.Source([]byte(b.String()))
	if err != nil {
		return b.String()
	}
	return string(src)
}

func (t *Triager) runStandalone(ctx context.Context, program string, lib files) (string, error) {
	prog := files{"main.go": []byte(program)}
	for n, b := range lib {
		prog["toml/"+n] = b
	}
	prog["go.mod"] = fmt.Appendf(nil, "module repro\n\ngo 1.24\n\nrequire %s v2.99.0\n\nreplace %[1]s => ./toml\n", manifest.GoToml)
	return t.Program(ctx, prog.tar())
}
