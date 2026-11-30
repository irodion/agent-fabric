package pyjson_test

import (
	"strings"
	"testing"

	"github.com/irodion/agent-fabric/go/internal/pyjson"
)

func TestDumpsWritesWhatPythonsJSONDumpsWrites(t *testing.T) {
	// json.dumps({"s": "a\x7fé\U0001f600\t\"\\\x01", "n": None, "b": True}), from Python.
	got := pyjson.Dumps(pyjson.Object{
		{Key: "s", Value: "a\x7fé\U0001f600\t\"\\\x01"}, {Key: "n", Value: nil}, {Key: "b", Value: true},
	})
	// | stands for a backslash before the escapes of é and 😀.
	want := strings.ReplaceAll(`{"s": "a\u007f|u00e9|ud83d|ude00\t\"\\\u0001", "n": null, "b": true}`, "|", `\`)
	if got != want {
		t.Errorf("Dumps = %s, want %s", got, want)
	}
}

func TestDumpsWritesAByteThatIsntUTF8AsPythonReadsItFromAFileName(t *testing.T) {
	// os.fsdecode(b"/home/\xff") is "/home/\udcff", which json.dumps writes so.
	if got, want := pyjson.Dumps("/home/\xff"), `"/home/\udcff"`; got != want {
		t.Errorf("Dumps = %s, want %s", got, want)
	}
}

func TestTruthyIsPythonsTruth(t *testing.T) {
	for _, value := range []any{nil, false, 0.0, "", []any{}, map[string]any{}} {
		if pyjson.Truthy(value) {
			t.Errorf("Truthy(%#v) = true", value)
		}
	}
	for _, value := range []any{true, 1.0, "x", []any{nil}, map[string]any{"": nil}} {
		if !pyjson.Truthy(value) {
			t.Errorf("Truthy(%#v) = false", value)
		}
	}
}
