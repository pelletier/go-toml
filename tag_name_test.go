package toml_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/internal/assert"
	"github.com/pelletier/go-toml/v2/unstable"
)

type taggedValue struct {
	Value int `toml:"wire_t" json:"wire_j" cfg:"wire_c"`
}

func TestEncoderSetTagName(t *testing.T) {
	var buf bytes.Buffer
	err := toml.NewEncoder(&buf).SetTagName("json").Encode(taggedValue{7})
	assert.NoError(t, err)
	assert.Equal(t, "wire_j = 7\n", buf.String())
}

func TestDecoderSetTagName(t *testing.T) {
	var dst taggedValue
	err := toml.NewDecoder(strings.NewReader("wire_j = 7\n")).SetTagName("json").DisallowUnknownFields().Decode(&dst)
	assert.NoError(t, err)
	assert.Equal(t, taggedValue{7}, dst)
}

func TestSetTagNameDefault(t *testing.T) {
	type doc struct {
		Name int `json:"alias"`
	}
	out, err := toml.Marshal(doc{1})
	assert.NoError(t, err)
	assert.Equal(t, "Name = 1\n", string(out))

	var dst doc
	assert.NoError(t, toml.Unmarshal([]byte("Name = 1\nalias = 2\n"), &dst))
	assert.Equal(t, doc{1}, dst)
}

func encodeWithTag(t *testing.T, tag string, v any) string {
	t.Helper()
	var buf bytes.Buffer
	assert.NoError(t, toml.NewEncoder(&buf).SetTagName(tag).Encode(v))
	return buf.String()
}

func decodeWithTag(t *testing.T, tag, doc string, dst any) {
	t.Helper()
	d := toml.NewDecoder(strings.NewReader(doc)).DisallowUnknownFields().SetTagName(tag)
	assert.NoError(t, d.Decode(dst))
}

func TestSetTagNameSwitch(t *testing.T) {
	var buf bytes.Buffer
	enc := toml.NewEncoder(&buf)
	dec := toml.NewDecoder(&buf).DisallowUnknownFields()
	for _, tc := range []struct{ tag, key string }{
		{"json", "wire_j"},
		{"cfg", "wire_c"},
		{"toml", "wire_t"},
		{"json", "wire_j"},
		{"", "wire_t"},
		{"JSON", "Value"},
	} {
		assert.True(t, enc.SetTagName(tc.tag) == enc)
		assert.True(t, dec.SetTagName(tc.tag) == dec)
		assert.NoError(t, enc.Encode(taggedValue{7}))
		assert.Equal(t, tc.key+" = 7\n", buf.String())
		var dst taggedValue
		assert.NoError(t, dec.Decode(&dst))
		assert.Equal(t, taggedValue{7}, dst)

		// The shortcuts always use the default, even after a custom plan was cached.
		out, err := toml.Marshal(taggedValue{8})
		assert.NoError(t, err)
		assert.Equal(t, "wire_t = 8\n", string(out))
		assert.NoError(t, toml.Unmarshal(out, &dst))
		assert.Equal(t, taggedValue{8}, dst)
	}
}

func TestSetTagNameFields(t *testing.T) {
	type doc struct {
		Missing int `toml:"-"`
		Empty   int `toml:"other" json:""`
		Skip    int `json:"-"`
		Dash    int `json:"-,"`
		Omit    int `json:",omitempty"`
		Zero    int `json:"z,omitzero"`
		Number  int `toml:",omitempty" json:"n,string"`
	}
	const want = "Missing = 1\nEmpty = 2\n- = 4\nn = 0\n"
	assert.Equal(t, want, encodeWithTag(t, "json", doc{Missing: 1, Empty: 2, Skip: 3, Dash: 4}))
	var dst doc
	decodeWithTag(t, "json", want+"Omit = 5\nz = 6\n", &dst)
	assert.Equal(t, doc{Missing: 1, Empty: 2, Dash: 4, Omit: 5, Zero: 6}, dst)

	err := toml.NewDecoder(strings.NewReader("other = 1\nSkip = 2\n[other_table]\n")).
		SetTagName("json").DisallowUnknownFields().Decode(&dst)
	var missing *toml.StrictMissingError
	assert.True(t, errors.As(err, &missing))
	assert.Equal(t, 3, len(missing.Errors))
	for i, key := range []string{"other", "Skip", "other_table"} {
		assert.Equal(t, toml.Key{key}, missing.Errors[i].Key())
	}
}

func TestSetTagNameFormatting(t *testing.T) {
	v := struct {
		First  int         `json:"first" comment:"note"`
		Second int         `json:"second" commented:"true"`
		List   []int       `json:"list" multiline:"true"`
		Child  taggedValue `json:"child" inline:"true"`
	}{1, 2, []int{3}, taggedValue{4}}
	const want = "# note\nfirst = 1\n# second = 2\nlist = [\n  3\n]\nchild = {wire_j = 4}\n"
	assert.Equal(t, want, encodeWithTag(t, "json", v))
}

func TestSetTagNameRecursiveOmitEmpty(t *testing.T) {
	type child struct {
		A int `toml:"a" json:"-"`
		B int `toml:"-" json:"b"`
	}
	type doc struct {
		Group child `toml:"group,omitempty" json:"group,omitempty"`
	}
	a, b := doc{child{A: 1}}, doc{child{B: 2}}
	assert.Equal(t, "[group]\na = 1\n", encodeWithTag(t, "toml", a))
	assert.Equal(t, "", encodeWithTag(t, "json", a))
	assert.Equal(t, "[group]\nb = 2\n", encodeWithTag(t, "json", b))
	assert.Equal(t, "", encodeWithTag(t, "toml", b))
}

func TestSetTagNameEmbedded(t *testing.T) {
	type Inner struct {
		*Inner
		ID int `json:"item" cfg:"code"`
	}
	type doc struct {
		*Inner `toml:"-" json:",inline" cfg:"nested"`
	}
	v := doc{&Inner{ID: 2}}
	assert.Equal(t, "", encodeWithTag(t, "json", doc{}))
	for _, tc := range []struct{ tag, want string }{
		{"toml", ""}, {"json", "item = 2\n"}, {"cfg", "[nested]\ncode = 2\n"},
	} {
		assert.Equal(t, tc.want, encodeWithTag(t, tc.tag, v))
		var dst doc
		decodeWithTag(t, tc.tag, tc.want, &dst)
		if tc.tag == "toml" {
			assert.Equal(t, doc{}, dst)
		} else {
			assert.Equal(t, v, dst)
		}
	}
	type shadow struct {
		Inner
		Direct int `json:"item"`
		Upper  int `json:"ITEM"`
	}
	var dst shadow
	decodeWithTag(t, "json", "item = 3\nITEM = 4\n", &dst)
	assert.Equal(t, shadow{Direct: 3, Upper: 4}, dst)
	dst.ID = 1
	assert.Equal(t, "item = 3\nITEM = 4\n", encodeWithTag(t, "json", dst))
}

func TestSetTagNameNested(t *testing.T) {
	type doc struct {
		Child taggedValue            `json:"obj"`
		Rows  []taggedValue          `json:"items"`
		ByKey map[string]taggedValue `json:"by_key"`
	}
	want := doc{taggedValue{1}, []taggedValue{{2}}, map[string]taggedValue{"Original": {3}}}
	for _, start := range []string{"obj.WiRe_J = 1", "obj = {wire_j = 1}", "[obj]\nwire_j = 1"} {
		var dst doc
		decodeWithTag(t, "json", start+"\n[[items]]\nwire_j = 2\n[by_key.Original]\nwire_j = 3\n", &dst)
		assert.Equal(t, want, dst)
	}
	var dst doc
	decodeWithTag(t, "json", encodeWithTag(t, "json", want), &dst)
	assert.Equal(t, want, dst)
}

func TestSetTagNameCapture(t *testing.T) {
	type doc struct {
		Plugin unstable.RawMessage `toml:"old" json:"extension"`
	}
	const input = "[extension]\nx = 42\n"
	var dst doc
	err := toml.NewDecoder(strings.NewReader(input)).SetTagName("json").
		EnableUnmarshalerInterface().DisallowUnknownFields().Decode(&dst)
	assert.NoError(t, err)
	assert.Equal(t, "x = 42\n", string(dst.Plugin))
	var buf bytes.Buffer
	err = toml.NewEncoder(&buf).EnableMarshalerInterface().SetTagName("json").Encode(dst)
	assert.NoError(t, err)
	assert.Equal(t, input, buf.String())
}

func TestSetTagNameConcurrent(t *testing.T) {
	t.Parallel()

	type doc struct {
		X int `toml:"a" custom:"b"`
	}
	for i := 0; i < 8; i++ {
		tag, key := "toml", "a"
		if i%2 == 0 {
			tag, key = "custom", "b"
		}
		t.Run(tag, func(t *testing.T) {
			t.Parallel()
			for j := 0; j < 20; j++ {
				want := key + " = 9\n"
				assert.Equal(t, want, encodeWithTag(t, tag, doc{9}))
				var dst doc
				decodeWithTag(t, tag, want, &dst)
				assert.Equal(t, doc{9}, dst)
			}
		})
	}
}
