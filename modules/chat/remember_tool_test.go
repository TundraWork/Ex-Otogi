package chat

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	contract "github.com/TundraWork/Ex-Otogi/pkg/chat"
	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// noterFor is otogi's remember in a reply to msgs.
func noterFor(h *harness, msgs ...otogi.Event) llm.Tool {
	return (&noter{m: h.m, p: h.m.profiles[0], to: chat1, msgs: msgs}).tool()
}

// parameters is a tool's parameters: their names, and those required.
func parameters(t *testing.T, tool llm.Tool) (props map[string]json.RawMessage, required []string) {
	t.Helper()
	var s struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if err := json.Unmarshal(tool.Function().Parameters, &s); err != nil {
		t.Fatal(err)
	}
	return s.Properties, s.Required
}

// A reply to several people's messages names which of them asked, from
// their names: the entry is about that one alone. Asked by a name not
// among them, or by none, nothing is noted.
func TestRememberAskedByInABatch(t *testing.T) {
	t.Parallel()
	h := newHarness(t, noting())
	tool := noterFor(h, h.message("Alice", "otogi remember I have an exam next Wednesday"), h.message("Bob", "and the weather?"))
	props, required := parameters(t, tool)
	if !strings.Contains(string(props["asked_by"]), `"enum":["Alice","Bob"]`) || !slices.Contains(required, "asked_by") {
		t.Fatalf("asked_by %s, required %v", props["asked_by"], required)
	}
	ctx := context.Background()
	for _, by := range []string{`"Carol"`, `""`} {
		if _, err := tool.Call(ctx, otogi.Event{}, json.RawMessage(`{"what":"Alice has an exam","class":"event","asked_by":`+by+`}`)); err == nil || !strings.Contains(err.Error(), "asked_by") {
			t.Fatalf("asked by %s: %v", by, err)
		}
	}
	if b := h.book(chat1); len(b) != 0 {
		t.Fatalf("noted %+v", b)
	}
	out, err := tool.Call(ctx, otogi.Event{}, json.RawMessage(`{"what":"Alice has an exam next Wednesday","class":"event","asked_by":"Alice"}`))
	if err != nil {
		t.Fatal(err)
	}
	b := h.book(chat1)
	if len(b) != 1 || b[0].Text != "Alice asked otogi to note: Alice has an exam next Wednesday" || len(b[0].People) != 1 || b[0].People["user:Alice"] != "Alice" {
		t.Fatalf("noted %v: book %+v", out, b)
	}
}

// A sender the platform gives no ID asks nothing: alone, nothing is noted;
// with someone named, they asked, and are not asked which.
func TestRememberSkipsSendersWithoutID(t *testing.T) {
	t.Parallel()
	h := newHarness(t, noting())
	anonymous := func(e *otogi.Event) { e.Actor.ID = "" }
	ctx := context.Background()
	args := json.RawMessage(`{"what":"the group meets on Fridays","class":"group"}`)
	if _, err := noterFor(h, h.message("Admins", "otogi remember this", anonymous)).Call(ctx, otogi.Event{}, args); err == nil || !strings.Contains(err.Error(), "nobody named asked") {
		t.Fatalf("anonymous alone: %v", err)
	}
	tool := noterFor(h, h.message("Admins", "otogi remember this", anonymous), h.message("Alice", "yes, remember it"))
	if props, _ := parameters(t, tool); props["asked_by"] != nil {
		t.Fatalf("asked which of one named sender: %s", props["asked_by"])
	}
	if _, err := tool.Call(ctx, otogi.Event{}, args); err != nil {
		t.Fatal(err)
	}
	if b := h.book(chat1); len(b) != 1 || len(b[0].People) != 1 || b[0].People["user:Alice"] != "Alice" || !strings.HasPrefix(b[0].Text, "Alice asked otogi") {
		t.Fatalf("book %+v", b)
	}
}

// Two senders who go by one name are both noted as asking when named, and
// alone in a batch are not asked which.
func TestRememberAskedBySharedName(t *testing.T) {
	t.Parallel()
	h := newHarness(t, noting())
	twin := func(e *otogi.Event) { e.Actor.ID = "user:Alice2" }
	tool := noterFor(h, h.message("Alice", "otogi remember this"), h.message("Alice", "me too", twin), h.message("Bob", "hm"))
	if _, err := tool.Call(context.Background(), otogi.Event{}, json.RawMessage(`{"what":"the group meets on Fridays","class":"group","asked_by":"Alice"}`)); err != nil {
		t.Fatal(err)
	}
	if b := h.book(chat1); len(b) != 1 || len(b[0].People) != 2 || b[0].Text != "Alice, Alice asked otogi to note: the group meets on Fridays" {
		t.Fatalf("book %+v", b)
	}
	tool = noterFor(h, h.message("Alice", "otogi remember this"), h.message("Alice", "me too", twin))
	if props, _ := parameters(t, tool); props["asked_by"] != nil {
		t.Fatalf("asked which of two who go by one name: %s", props["asked_by"])
	}
	if _, err := tool.Call(context.Background(), otogi.Event{}, json.RawMessage(`{"what":"the group meets on Saturdays","class":"group"}`)); err != nil {
		t.Fatal(err)
	}
	if b := h.book(chat1); len(b) != 2 || len(b[1].People) != 2 {
		t.Fatalf("book %+v", b)
	}
}

// Someone named like an operator, in a batch with the operator, asks as
// themselves: the name as the turn gives it, marks and all, is taken first.
func TestRememberAskedByAsMarked(t *testing.T) {
	t.Parallel()
	h := newHarness(t, noting())
	h.m.operators = func() []string { return []string{"telegram:user:Alice"} }
	namesake := func(e *otogi.Event) { e.Actor.ID = "user:Mallory" }
	tool := noterFor(h, h.message("Alice", "otogi hi"), h.message("Alice", "otogi remember this", namesake))
	props, _ := parameters(t, tool)
	if !strings.Contains(string(props["asked_by"]), `"enum":["Alice `+operatorMark+`","Alice"]`) {
		t.Fatalf("asked_by %s", props["asked_by"])
	}
	ctx := context.Background()
	for _, c := range []struct{ by, who string }{{"Alice", "user:Mallory"}, {"Alice " + operatorMark, "user:Alice"}} {
		args, _ := json.Marshal(map[string]string{"what": "the group meets on Fridays", "class": "group", "asked_by": c.by})
		if _, err := tool.Call(ctx, otogi.Event{}, args); err != nil {
			t.Fatal(err)
		}
		b := h.book(chat1)
		if e := b[len(b)-1]; len(e.People) != 1 || e.People[c.who] == "" {
			t.Fatalf("asked by %q: %+v, want about %s alone", c.by, e, c.who)
		}
	}
}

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
	if len(b) != 1 || b[0].Text != want || b[0].Class != "event" || b[0].HalfLife != 7 || !b[0].Reviewed.Equal(h.now) || b[0].People["user:Alice"] != "Alice "+operatorMark || len(b[0].People) != 1 || b[0].Source != contract.FromRemember || b[0].AddedBy != "telegram:user:Alice" {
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
