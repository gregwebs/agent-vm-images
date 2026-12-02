package orderedjson

import (
	"bytes"
	"strings"
	"testing"
)

// Every expected byte in this file was produced once by Python, with
//
//	python3 -c 'import json; …; print(json.dumps(document, indent=2))'
//
// over the document the test builds, so a vector is Python's layout and not this
// package's opinion of it. The command and its output are quoted in the PR.

const pythonDocument = `{
  "importers": {
    ".": {
      "dependencies": {
        "@deepseek-ai/dsh": {
          "specifier": "0.1.5-rc.2",
          "version": "0.1.5-rc.2"
        }
      }
    }
  },
  "packages": {
    "leaf@1.0.0": {
      "resolution": {
        "integrity": "sha512-fixture"
      }
    }
  },
  "snapshots": {
    "declarations@1.0.0": {
      "dependencies": {}
    }
  },
  "empty_object": {},
  "empty_array": [],
  "count": 3,
  "ok": true,
  "no": false,
  "nothing": null
}`

const pythonDocumentCompact = `{"importers": {".": {"dependencies": {"@deepseek-ai/dsh": {"specifier": "0.1.5-rc.2", "version": "0.1.5-rc.2"}}}}, "packages": {"leaf@1.0.0": {"resolution": {"integrity": "sha512-fixture"}}}, "snapshots": {"declarations@1.0.0": {"dependencies": {}}}, "empty_object": {}, "empty_array": [], "count": 3, "ok": true, "no": false, "nothing": null}`

// sampleDocument builds the document the two vectors above were printed from, in
// Python's insertion order.
func sampleDocument() *Object {
	dependencies := New()
	dependencies.Set("@deepseek-ai/dsh", dependenciesOf())

	importer := New()
	importer.Set("dependencies", dependencies)

	importers := New()
	importers.Set(".", importer)

	resolution := New()
	resolution.Set("integrity", Value("sha512-fixture"))
	leaf := New()
	leaf.Set("resolution", resolution)

	packages := New()
	packages.Set("leaf@1.0.0", leaf)

	declaration := New()
	declaration.Set("dependencies", New())
	snapshots := New()
	snapshots.Set("declarations@1.0.0", declaration)

	root := New()
	root.Set("importers", importers)
	root.Set("packages", packages)
	root.Set("snapshots", snapshots)
	root.Set("empty_object", New())
	root.Set("empty_array", []Value{})
	root.Set("count", Value(int64(3)))
	root.Set("ok", Value(true))
	root.Set("no", Value(false))
	root.Set("nothing", nil)
	return root
}

func dependenciesOf() *Object {
	selection := New()
	selection.Set("specifier", Value("0.1.5-rc.2"))
	selection.Set("version", Value("0.1.5-rc.2"))
	return selection
}

func TestIndent2MatchesPython(t *testing.T) {
	if got := string(Indent2(sampleDocument())); got != pythonDocument {
		t.Fatalf("Indent2 differs from Python's json.dumps(indent=2):\n%s", got)
	}
}

func TestCompactMatchesPython(t *testing.T) {
	if got := string(Compact(sampleDocument())); got != pythonDocumentCompact {
		t.Fatalf("Compact differs from Python's json.dumps():\n%s", got)
	}
}

// TestStringEscaping pins the escape table: Python's ensure_ascii escapes
// everything outside space..tilde except the two quotes, five controls get their
// short form, every other control and every non-ASCII rune gets \u, and the three
// characters an HTML encoder would change are left alone.
func TestStringEscaping(t *testing.T) {
	document := New()
	document.Set("escapes", Value("quote \" backslash \\ newline \n tab \t carriage \r backspace \b formfeed \f"))
	document.Set("unicode", Value("é 日本語 😀"))
	document.Set("del", Value("\x7f"))
	document.Set("controls", Value("\x00\x01\x1f"))
	document.Set("html", Value("a/b<c>&d"))
	want := `{"escapes": "quote \" backslash \\ newline \n tab \t carriage \r backspace \b formfeed \f", "unicode": "\u00e9 \u65e5\u672c\u8a9e \ud83d\ude00", "del": "\u007f", "controls": "\u0000\u0001\u001f", "html": "a/b<c>&d"}`
	if got := string(Compact(document)); got != want {
		t.Fatalf("compact escapes:\n got %s\nwant %s", got, want)
	}
	indented := `{
  "escapes": "quote \" backslash \\ newline \n tab \t carriage \r backspace \b formfeed \f",
  "unicode": "\u00e9 \u65e5\u672c\u8a9e \ud83d\ude00",
  "del": "\u007f",
  "controls": "\u0000\u0001\u001f",
  "html": "a/b<c>&d"
}`
	if got := string(Indent2(document)); got != indented {
		t.Fatalf("indented escapes:\n got %s\nwant %s", got, indented)
	}
}

// TestDuplicateKeyReplacesInPlace is `json.loads` on a duplicate member: the last
// value wins and the key keeps its first position.
func TestDuplicateKeyReplacesInPlace(t *testing.T) {
	value, err := Decode([]byte(`{"a": 1, "b": 2, "a": 3}`))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := "{\n  \"a\": 3,\n  \"b\": 2\n}"
	if got := string(Indent2(value)); got != want {
		t.Fatalf("duplicate key:\n got %s\nwant %s", got, want)
	}
}

// TestSetKeepsPositionAndAppends is the dict assignment the fixture relies on.
func TestSetKeepsPositionAndAppends(t *testing.T) {
	object := New()
	object.Set("a", Value(int64(1)))
	object.Set("b", Value(int64(2)))
	object.Set("a", Value(int64(9)))
	object.Set("c", Value(int64(3)))
	want := `{"a": 9, "b": 2, "c": 3}`
	if got := string(Compact(object)); got != want {
		t.Fatalf("set:\n got %s\nwant %s", got, want)
	}
}

// TestRenameMovesTheKeyToTheEnd is `d[new] = d.pop(old)`, which is why the
// fixture's rename of a graph key changes the published bytes rather than only a
// value.
func TestRenameMovesTheKeyToTheEnd(t *testing.T) {
	object := New()
	object.Set("a", Value(int64(1)))
	object.Set("b", Value(int64(2)))
	object.Set("c", Value(int64(3)))
	if err := object.Rename("a", "c"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	want := `{"b": 2, "c": 1}`
	if got := string(Compact(object)); got != want {
		t.Fatalf("rename:\n got %s\nwant %s", got, want)
	}
	if err := object.Rename("missing", "x"); err == nil {
		t.Fatal("renaming an absent key was accepted")
	}
}

// TestDecodeRoundTrip is the property the fixture depends on: decoding the bytes
// a previous encode produced gives back the same bytes.
func TestDecodeRoundTrip(t *testing.T) {
	value, err := Decode([]byte(pythonDocument))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := string(Indent2(value)); got != pythonDocument {
		t.Fatalf("round trip:\n got %s\nwant %s", got, pythonDocument)
	}
	compact, err := Decode([]byte(pythonDocumentCompact))
	if err != nil {
		t.Fatalf("decode compact: %v", err)
	}
	if got := string(Indent2(compact)); got != pythonDocument {
		t.Fatalf("compact round trip:\n got %s\nwant %s", got, pythonDocument)
	}
}

// TestDecodeRefusesWhatTheFixturesDoNotCarry: a fraction, an exponent, a raw
// control character and trailing bytes are refusals, not values rounded or
// ignored. Emulating Python's float repr is a promise this package does not make,
// so it says so instead of guessing.
func TestDecodeRefusesWhatTheFixturesDoNotCarry(t *testing.T) {
	for _, body := range []string{
		`{"a": 1.5}`,
		`{"a": 1e3}`,
		"{\"a\": \"raw\x01control\"}",
		`{"a": 1} trailing`,
		`{"a": }`,
		`{"a": 1`,
		`[1 2]`,
		`{"a": "\ud83d"}`,
	} {
		if _, err := Decode([]byte(body)); err == nil {
			t.Errorf("decoded %q, want a refusal", body)
		}
	}
}

// TestDecodeKeepsIntegerValues: an integer stays an integer through both
// encoders, including a negative one.
func TestDecodeKeepsIntegerValues(t *testing.T) {
	value, err := Decode([]byte(`{"a": -7, "b": 0, "c": 9223372036854775807}`))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := `{"a": -7, "b": 0, "c": 9223372036854775807}`
	if got := string(Compact(value)); got != want {
		t.Fatalf("integers:\n got %s\nwant %s", got, want)
	}
}

// TestObjectAccessorsRefuseForeignTypes: a caller that took a string for an
// object gets a diagnostic naming what it found, not a panic.
func TestObjectAccessorsRefuseForeignTypes(t *testing.T) {
	if _, err := ObjectValue(Value("x"), "graph.packages"); err == nil ||
		!strings.Contains(err.Error(), "graph.packages is a string, not an object") {
		t.Fatalf("ObjectValue: %v", err)
	}
	if _, err := ArrayValue(New(), "graph.list"); err == nil ||
		!strings.Contains(err.Error(), "graph.list is an object, not an array") {
		t.Fatalf("ArrayValue: %v", err)
	}
}

// TestKeysAndDelete: the fixture iterates a copy of the keys and deletes while it
// walks, so both have to be the object's own order and state.
func TestKeysAndDelete(t *testing.T) {
	object := New()
	object.Set("a", Value(int64(1)))
	object.Set("b", Value(int64(2)))
	object.Set("c", Value(int64(3)))
	keys := object.Keys()
	snapshot := append([]string(nil), keys...)
	object.Delete("a")
	if strings.Join(keys, " ") != "a b c" || strings.Join(snapshot, " ") != "a b c" {
		t.Fatalf("Keys did not return a snapshot: %v", keys)
	}
	if strings.Join(object.Keys(), " ") != "b c" || object.Len() != 2 {
		t.Fatalf("after Delete: %v (%d)", object.Keys(), object.Len())
	}
	if object.Delete("a") {
		t.Fatal("deleting an absent key reported success")
	}
}

// TestIndent2EmptyContainers: Python writes `{}` and `[]` for empties even with
// an indent, and a fixture with an empty overrides map depends on the bytes.
func TestIndent2EmptyContainers(t *testing.T) {
	if got := string(Indent2(New())); got != "{}" {
		t.Errorf("empty object: %q", got)
	}
	if got := string(Indent2([]Value{})); got != "[]" {
		t.Errorf("empty array: %q", got)
	}
	if !bytes.Equal(Indent2(New()), []byte("{}")) {
		t.Error("empty object is not the two bytes Python writes")
	}
}
