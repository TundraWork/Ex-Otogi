package chat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/TundraWork/Ex-Otogi/pkg/llm"
)

// noting is an agent that keeps a memory and has remember.
func noting() ProfileConfig {
	p := rememberer()
	p.Memory.Remember = true
	return p
}

// remembering is the model calling remember with args.
func remembering(args map[string]string) llm.Response {
	raw, _ := json.Marshal(args)
	return llm.Response{Turn: llm.Turn{Role: llm.RoleModel, Calls: []llm.Call{{ID: "n", Name: rememberTool, Args: raw}}}, Finish: llm.FinishToolCalls}
}

// notedResult is what the agent's remember call gave it: the entry's text,
// or the error it was told.
func notedResult(t *testing.T, h *harness) (string, string) {
	t.Helper()
	recs := toolRecords(h)
	if len(recs) != 1 || recs[0]["function"] != rememberTool {
		t.Fatalf("chat.tool %+v", recs)
	}
	if e, ok := recs[0]["error"].(string); ok {
		return "", e
	}
	var out struct {
		Noted string `json:"noted"`
	}
	if err := json.Unmarshal(recs[0]["result"].(json.RawMessage), &out); err != nil {
		t.Fatal(err)
	}
	return out.Noted, ""
}

// An agent with remember notes what it is asked to at once, under the class
// it names, as asked by the sender, about them; the operator mark stays out
// of the text. With an empty memory it has the tool too.
func TestRememberNotes(t *testing.T) {
	t.Parallel()
	h := newHarness(t, noting())
	h.m.operators = func() []string { return []string{"telegram:user:Alice"} }
	h.llm["otogi"].responses = []llm.Response{remembering(map[string]string{"what": "Alice has an exam next Wednesday", "class": "Event"}), answer("Noted!")}
	h.mustHandle(h.message("Alice", "otogi remember: I have an exam next Wednesday"))
	if !offers(h.llm["otogi"].requests[0], rememberTool) {
		t.Fatal("not offered remember")
	}
	want := "Alice asked otogi to note: Alice has an exam next Wednesday"
	if got, failed := notedResult(t, h); got != want || failed != "" {
		t.Fatalf("noted %q (%s), want %q", got, failed, want)
	}
	b := h.book(chat1)
	if len(b) != 1 || b[0].Text != want || b[0].Class != "event" || b[0].HalfLife != 7 || !b[0].Reviewed.Equal(h.now) || b[0].People["user:Alice"] != "Alice "+operatorMark || len(b[0].People) != 1 {
		t.Fatalf("book %+v", b)
	}
}

// A note that is empty, too long, or of no class is refused, and nothing is
// noted; an agent without remember is not offered it.
func TestRememberRefuses(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		args map[string]string
		want string
	}{
		{"empty", map[string]string{"what": "  ", "class": "event"}, "say what to note"},
		{"long", map[string]string{"what": strings.Repeat("长", rememberMostRunes+1), "class": "event"}, "too long"},
		{"class", map[string]string{"what": "Alice knits", "class": "hobby"}, `class "hobby"`},
	} {
		h := newHarness(t, noting())
		h.llm["otogi"].responses = []llm.Response{remembering(c.args), answer("Hm.")}
		h.mustHandle(h.message("Alice", "otogi remember this"))
		if _, failed := notedResult(t, h); !strings.Contains(failed, c.want) {
			t.Errorf("%s: error %q, want %q", c.name, failed, c.want)
		}
		if b := h.book(chat1); len(b) != 0 {
			t.Errorf("%s: noted %+v", c.name, b)
		}
	}
	h := newHarness(t, rememberer())
	h.mustHandle(h.message("Alice", "otogi remember this"))
	if offers(h.llm["otogi"].requests[0], rememberTool) {
		t.Fatal("offered remember without memory.remember")
	}
}
