package edit_test

import (
	"testing"

	"github.com/pelletier/go-toml/v2/unstable"
	"github.com/pelletier/go-toml/v2/unstable/edit"
)

// TestRawMessageInNewInlineArrayElement verifies that a RawMessage set into a new
// element of an inline array is written verbatim, so a caller who passes exact
// TOML bytes gets those bytes instead of a number array.
//
// This covers Set in the unstable edit package. When the key path appends a new
// element to an inline array and continues past it, the value was wrapped in maps
// and encoded, and unstable.RawMessage is a byte slice, so it came out as
// [34, 120, 34] rather than "x". The result was still valid TOML, so the
// post-edit validation accepted it and the value was silently wrong.
//
// The test appends a new inline-table element to an inline array and expects the
// raw bytes in the output, then does the same for a deeper path.
func TestRawMessageInNewInlineArrayElement(t *testing.T) {
	tests := []struct {
		name  string
		doc   string
		key   []string
		value unstable.RawMessage
		want  string
	}{
		{
			name:  "one level into the new element",
			doc:   "a = [{u = \"1\"}]\n",
			key:   []string{"a", "1", "u"},
			value: unstable.RawMessage(`"x"`),
			want:  "a = [{u = \"1\"}, {u = \"x\"}]\n",
		},
		{
			name:  "two levels into the new element",
			doc:   "a = [{u = \"1\"}]\n",
			key:   []string{"a", "1", "u", "v"},
			value: unstable.RawMessage(`'raw'`),
			want:  "a = [{u = \"1\"}, {u = {v = 'raw'}}]\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, err := edit.Parse([]byte(tt.doc))
			if err != nil {
				t.Fatal(err)
			}
			if err := d.Set(tt.key, tt.value); err != nil {
				t.Fatal(err)
			}
			if got := d.String(); got != tt.want {
				t.Fatalf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}
