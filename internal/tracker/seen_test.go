package tracker

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2/internal/assert"
	"github.com/pelletier/go-toml/v2/unstable"
)

func TestEntrySize(t *testing.T) {
	// Validate no regression on the size of entry{}. This is a critical bit for
	// performance of unmarshaling documents. Should only be increased with care
	// and a very good reason.
	maxExpectedEntrySize := 48
	entrySize := int(reflect.TypeOf(entry{}).Size())
	assert.True(t,
		entrySize <= maxExpectedEntrySize,
		"Expected entry to be less than or equal to %d, got: %d",
		maxExpectedEntrySize, entrySize,
	)
}

func TestKeyKindString(t *testing.T) {
	expected := map[keyKind]string{
		invalidKind:    "invalid",
		valueKind:      "value",
		kvTableKind:    "kv-table",
		tableKind:      "table",
		arrayTableKind: "array-table",
		anonymousKind:  "anonymous",
	}
	for k, s := range expected {
		assert.Equal(t, s, k.String())
	}
}

func TestKeyKindStringUnknownPanics(t *testing.T) {
	assert.Panics(t, func() {
		_ = keyKind(0xFF).String()
	})
}

func parseExpr(t *testing.T, doc string) *unstable.Node {
	t.Helper()
	p := &unstable.Parser{}
	p.KeepComments = true
	p.Reset([]byte(doc))
	assert.True(t, p.NextExpression())
	return p.Expression()
}

func TestSeenTrackerFreshReset(t *testing.T) {
	node := parseExpr(t, "a = 1")
	st := SeenTracker{}
	first, err := st.CheckExpression(node)
	assert.NoError(t, err)
	assert.False(t, first)
}

func TestSeenTrackerUnexpectedKind(t *testing.T) {
	node := parseExpr(t, "# just a comment")
	st := SeenTracker{}
	_, err := st.CheckExpression(node)
	assert.Error(t, err)
}

// checkDoc feeds every expression of doc to st and returns the first error.
func checkDoc(t *testing.T, st *SeenTracker, doc string) error {
	t.Helper()
	p := &unstable.Parser{}
	p.Reset([]byte(doc))
	for p.NextExpression() {
		if _, err := st.CheckExpression(p.Expression()); err != nil {
			return err
		}
	}
	assert.NoError(t, p.Error())
	return nil
}

// TestSeenTrackerIndexMatchesScan checks that the name index accepts and
// rejects exactly what the linear search does. buildIndex is called up front
// so that the cases stay readable instead of having to make find build it.
func TestSeenTrackerIndexMatchesScan(t *testing.T) {
	examples := []struct {
		name string
		doc  string
		fail bool
	}{
		{"keys", "a = 1\nb = 2\n", false},
		{"duplicate key", "a = 1\na = 2\n", true},
		{"dotted keys", "a.b = 1\na.c = 2\n", false},
		{"duplicate dotted key", "a.b = 1\na.b = 2\n", true},
		{"key over dotted table", "a.b = 1\na = 2\n", true},
		{"tables", "[a]\nx = 1\n[b]\nx = 1\n", false},
		{"duplicate table", "[a]\n[a]\n", true},
		{"super table after sub table", "[a.b]\nx = 1\n[a]\ny = 2\n", false},
		{"table over key", "a = 1\n[a]\n", true},
		{"array table", "[[a]]\nx = 1\n[[a]]\nx = 2\n", false},
		{"duplicate key in array table element", "[[a]]\nx = 1\nx = 2\n", true},
		{"array table over table", "[a]\n[[a]]\n", true},
		{"array table sub tables", "[[a]]\n[a.b]\nx = 1\n[[a]]\n[a.b]\nx = 2\n", false},
		{"array table between tables", "[[a]]\nx = 1\n[b]\ny = 1\n[[a]]\nx = 2\n[c]\ny = 1\n", false},
		{"inline table", "a = {x = 1, y = 2}\n", false},
		{"duplicate key in inline table", "a = {x = 1, x = 2}\n", true},
		{"inline tables in array", "a = [{x = 1}, {x = 2}]\n", false},
		{"duplicate key in inline table in array", "a = [{x = 1, x = 2}]\n", true},
	}

	for _, e := range examples {
		t.Run(e.name, func(t *testing.T) {
			for _, indexed := range []bool{false, true} {
				var st SeenTracker
				st.Reset()
				if indexed {
					st.buildIndex()
				}
				err := checkDoc(t, &st, e.doc)
				if e.fail {
					assert.Error(t, err, "indexed: %v", indexed)
				} else {
					assert.NoError(t, err, "indexed: %v", indexed)
				}
			}
		})
	}
}

// TestSeenTrackerLongScansBuildIndex checks that a table with more keys than
// find is willing to search switches to the index, and still reports a key
// defined twice.
func TestSeenTrackerLongScansBuildIndex(t *testing.T) {
	var doc strings.Builder
	for i := 0; i < 4000; i++ {
		fmt.Fprintf(&doc, "k%d = 1\n", i)
	}

	var st SeenTracker
	assert.NoError(t, checkDoc(t, &st, doc.String()))
	assert.True(t, st.index != nil, "expected find to have built the index")
	assert.Error(t, checkDoc(t, &st, "k0 = 2\n"))
}

// TestSeenTrackerIndexSurvivesArrayTables checks that the index still answers
// correctly after clear has renumbered the entries, including when an array
// table element is followed by expressions that outlive it.
func TestSeenTrackerIndexSurvivesArrayTables(t *testing.T) {
	var doc strings.Builder
	for i := 0; i < 4000; i++ {
		fmt.Fprintf(&doc, "k%d = 1\n", i)
	}
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&doc, "[[a]]\nx = 1\ny = [{z = 1}]\n[t%d]\nw = [{v = 1}]\n", i)
	}

	var st SeenTracker
	assert.NoError(t, checkDoc(t, &st, doc.String()))
	assert.True(t, st.index != nil, "expected find to have built the index")

	// Everything that outlived the elements is still seen: the keys of the
	// root table, and the tables defined between two elements.
	assert.Error(t, checkDoc(t, &st, "[k0]\n"))

	var st2 SeenTracker
	assert.NoError(t, checkDoc(t, &st2, doc.String()))
	assert.Error(t, checkDoc(t, &st2, "[t0]\n"))
}
