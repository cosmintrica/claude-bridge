package bridge

import (
	"math"
	"testing"
)

func TestToolArgumentsFromTheTerminal(t *testing.T) {
	a, err := ParseToolArgs([]string{"to=abc123", "text=Salut = buna", "reply_to=4", "wake=false", "files=src/a.js", "files=src/b.js"})
	mustOK(t, err)
	eq(t, a["to"], "abc123")
	eq(t, a["text"], "Salut = buna", "only the first = splits")
	eq(t, a["reply_to"], float64(4))
	eq(t, a["wake"], false)
	eq(t, a["files"], []any{"src/a.js", "src/b.js"})
	bad, _ := ParseToolArgs([]string{"limit=abc"})
	eq(t, math.IsNaN(bad["limit"].(float64)), true)
	j, err := ParseToolArgs([]string{`{"to":"x","files":["a"]}`})
	mustOK(t, err)
	eq(t, j["files"], []any{"a"})
	_, err = ParseToolArgs([]string{"=x"})
	mustFail(t, err, "is not key=value")
}
