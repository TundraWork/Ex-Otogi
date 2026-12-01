package chat

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// richAnswer is a model's answer with formatting, as a provider parses it.
func richAnswer(r *otogi.RichText) llm.Response {
	resp := answer(r.String())
	resp.Turn.Content = r.Message()
	data, _ := json.Marshal(r.String())
	resp.Turn.Native = &llm.Native{Provider: "fake", Data: data}
	return resp
}

// mentionsIn is the mentions of a sent message: the text of each, and whom.
func mentionsIn(msg otogi.Message) map[string]string {
	out := map[string]string{}
	for _, p := range msg.Parts {
		for _, a := range p.Annotations {
			if a.Kind == otogi.AnnotationMention {
				out[p.Text[a.Offset:a.Offset+a.Length]] = a.Target
			}
		}
	}
	return out
}

// lastReply is the payload of the last chat.reply record.
func (h *harness) lastReply() map[string]any {
	h.t.Helper()
	for i := len(h.host.records) - 1; i >= 0; i-- {
		if r := h.host.records[i]; r.Kind == "chat.reply" {
			return r.Payload.(map[string]any)
		}
	}
	h.t.Fatal("no chat.reply record")
	return nil
}

// In a group, an @ and the name of someone the request shows becomes a
// mention of them, by the name the platform gives or the people list's;
// the longest name that follows counts. A name two people share, a name
// no one shown has, and an @ in code or a link stay text.
func TestMentionsInAGroup(t *testing.T) {
	h := newHarness(t)
	h.know(PersonConfig{User: "telegram:user:45", Name: "苗润"})
	named := func(name string) func(*otogi.Event) { return func(e *otogi.Event) { e.Actor.Name = name } }
	h.mustHandle(h.message("45", "hi", named("Miao")))
	h.mustHandle(h.message("Bob", "yo"))
	h.mustHandle(h.message("Bobby", "hey"))
	h.mustHandle(h.message("Sam1", "a", named("Sam")))
	h.mustHandle(h.message("Sam2", "b", named("Sam")))

	var r otogi.RichText
	r.Write("@苗润 @Miao @Bobby @Bob @Sam @Nobody ")
	r.Mark(otogi.AnnotationCode, "", func() { r.Write("@Bob") })
	r.Write(" ")
	r.Mark(otogi.AnnotationLink, "https://x.example", func() { r.Write("@Bob") })
	r.Write("\n")
	r.Mark(otogi.AnnotationPreformatted, "", func() { r.Write("say @Bob") })
	h.llm["otogi"].responses = []llm.Response{richAnswer(&r), answer("@润润 @苗润")}
	h.mustHandle(h.message("Carol", "otogi, who is here?"))

	want := map[string]string{"@苗润": "user:45", "@Miao": "user:45", "@Bobby": "user:Bobby", "@Bob": "user:Bob"}
	if got := mentionsIn(h.streams[0].final); !mapsEqual(got, want) {
		t.Errorf("mentions %v, want %v", got, want)
	}
	reply := h.lastReply()
	made := []mentionRecord{{"苗润", "user:45"}, {"Miao", "user:45"}, {"Bobby", "user:Bobby"}, {"Bob", "user:Bob"}}
	if got, _ := reply["mentions"].([]mentionRecord); !slices.Equal(got, made) {
		t.Errorf("recorded mentions %v, want %v", got, made)
	}
	if got, _ := reply["ambiguous_mentions"].([]string); !slices.Equal(got, []string{"Sam"}) {
		t.Errorf("recorded ambiguous %v", got)
	}
	if !strings.Contains(h.llm["otogi"].requests[0].System, mentionRule) {
		t.Error("the system prompt does not say how to @")
	}

	// A changed people list applies to the next reply.
	h.know(PersonConfig{User: "telegram:user:45", Name: "润润"})
	h.mustHandle(h.message("Carol", "otogi, and now?"))
	if got := mentionsIn(h.streams[1].final); !mapsEqual(got, map[string]string{"@润润": "user:45"}) {
		t.Errorf("after the list changed: %v", got)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// Only those the request shows may be mentioned: not someone past the
// recent chat, nor the account itself; and no one in a private chat.
func TestMentionsOnlyWhomTheRequestShows(t *testing.T) {
	two := 2
	h := newHarness(t, ProfileConfig{Name: "otogi", Label: "Otogi", Keywords: []string{"otogi"}, Provider: "otogi", Model: "m", Context: &two})
	h.llm["otogi"].responses = []llm.Response{answer("hi"), answer("@Old @Me @Bob"), answer("@Bob")}
	h.mustHandle(h.message("Old", "long ago"))
	h.mustHandle(h.message("Bob", "otogi, hello"))
	h.echo(h.streams[0], func(e *otogi.Event) { e.Actor.Name = "Me" })
	h.mustHandle(h.message("Carol", "one"))
	h.mustHandle(h.message("Bob", "otogi, two"))
	if got := mentionsIn(h.streams[1].final); !mapsEqual(got, map[string]string{"@Bob": "user:Bob"}) {
		t.Errorf("mentions %v, want only Bob", got)
	}

	h.mustHandle(h.message("Bob", "otogi, three", func(e *otogi.Event) { e.Conversation.Kind = otogi.ConversationDirect }))
	if got := mentionsIn(h.streams[2].final); len(got) != 0 {
		t.Errorf("mentions in a private chat: %v", got)
	}
}

// A reply continuing a thread may mention who spoke in its earlier turns,
// whether their messages are among the recent lines or older; they are not
// introduced again among the people the request names.
func TestMentionsInAThread(t *testing.T) {
	for name, between := range map[string]int{"recent": 1, "older": 8} {
		t.Run(name, func(t *testing.T) {
			two := 2
			h := newHarness(t, ProfileConfig{Name: "otogi", Label: "Otogi", Keywords: []string{"otogi"}, Provider: "otogi", Model: "m", Context: &two})
			h.know(PersonConfig{User: "telegram:user:Alice", Note: "likes tea"})
			h.llm["otogi"].responses = []llm.Response{answer("hi"), answer("@Alice see")}
			h.mustHandle(h.message("Alice", "otogi, hi"))
			for range between {
				h.mustHandle(h.message("Carol", "chatter"))
			}
			h.mustHandle(h.message("Bob", "and you?", replyingTo("agent-1")))
			if got := mentionsIn(h.streams[1].final); !mapsEqual(got, map[string]string{"@Alice": "user:Alice"}) {
				t.Errorf("mentions %v", got)
			}
			if text := lastUserText(h.llm["otogi"].requests[1]); strings.Contains(text, "likes tea") {
				t.Errorf("Alice introduced again:\n%s", text)
			}
		})
	}
}

// Marking the @s changes neither the model's answer nor the thread's turns,
// even with no label to join the reply to; and a label is not read for @s.
func TestMentionsLeaveTheTurnAlone(t *testing.T) {
	h := newHarness(t, ProfileConfig{Name: "otogi", Keywords: []string{"otogi"}, Provider: "otogi", Model: "m"})
	resp := answer("@Bob hi")
	h.llm["otogi"].responses = []llm.Response{resp}
	h.mustHandle(h.message("Bob", "otogi, hello"))
	if got := mentionsIn(h.streams[0].final); len(got) != 1 {
		t.Fatalf("mentions %v", got)
	}
	if len(resp.Turn.Content.Parts[0].Annotations) != 0 {
		t.Errorf("the answer was changed: %+v", resp.Turn.Content.Parts[0].Annotations)
	}
	ids, _ := h.lastReply()["turns"].([]int64)
	turns, err := h.m.store.path(context.Background(), ids[len(ids)-1])
	if err != nil {
		t.Fatal(err)
	}
	for _, turn := range turns {
		for _, p := range turn.Turn.Content.Parts {
			if len(p.Annotations) != 0 {
				t.Errorf("a kept turn has %+v", p.Annotations)
			}
		}
	}

	h = newHarness(t, ProfileConfig{Name: "otogi", Label: "@Bob", Keywords: []string{"otogi"}, Provider: "otogi", Model: "m"})
	h.mustHandle(h.message("Bob", "otogi, hello"))
	if got := mentionsIn(h.streams[0].final); len(got) != 0 {
		t.Errorf("the label was read for @s: %v", got)
	}
}

// mark changes nothing of the message it is given: not its parts, nor the
// array its annotations are in, which a thread's turn may share.
func TestMarkCopies(t *testing.T) {
	t.Parallel()
	names := mentionNames{"Bob": {"user:Bob"}}
	annotations := make([]otogi.Annotation, 1, 4)
	annotations[0] = otogi.Annotation{Offset: 6, Length: 2, Kind: otogi.AnnotationBold}
	msg := otogi.TextMessage("@Bob, hi")
	msg.Parts[0].Annotations = annotations
	out, made := names.mark(msg)
	if len(made.made) != 1 || len(out.Parts[0].Annotations) != 2 {
		t.Fatalf("marked %+v, %+v", out.Parts[0].Annotations, made)
	}
	if len(msg.Parts[0].Annotations) != 1 || annotations[:2][1].Kind != "" {
		t.Errorf("the message was changed: %+v, %+v", msg.Parts[0].Annotations, annotations[:2])
	}
}

// The @s of what the agent writes after its sticker did not go are
// recorded, as that message went out; those of a message that did not go
// are not.
func TestMentionsRecordedOnlyWhenSent(t *testing.T) {
	box := newStickerBox()
	box.gone = map[int]bool{3: true}
	h := newStickerHarness(t, box)
	h.llm["otogi"].responses = []llm.Response{picks("Here.", 3), answer("@Alice that one's gone.")}
	h.mustHandle(h.message("Alice", "otogi"))
	if len(h.sends) != 1 || len(mentionsIn(h.sends[0].msg)) != 1 {
		t.Fatalf("sends %+v", h.sends)
	}
	if got, _ := h.lastReply()["mentions"].([]mentionRecord); !slices.Equal(got, []mentionRecord{{"Alice", "user:Alice"}}) {
		t.Errorf("after a failed sticker, recorded %v", got)
	}

	h = newHarness(t)
	h.llm["otogi"].responses = []llm.Response{answer("@Alice hi")}
	h.closeErr = errors.New("refused")
	_ = h.handle(h.message("Alice", "otogi"))
	if reply := h.lastReply(); reply["error"] == nil || reply["mentions"] != nil {
		t.Errorf("a reply that did not go recorded %+v", reply)
	}

	// Words said before a tool, which did not go either.
	h = newStickerHarness(t, newStickerBox())
	h.llm["otogi"].responses = []llm.Response{picks("@Alice here.", 1)}
	h.closeErr = errors.New("refused")
	_ = h.handle(h.message("Alice", "otogi"))
	if reply := h.lastReply(); reply["error"] == nil || reply["mentions"] != nil {
		t.Errorf("words before a tool that did not go recorded %+v", reply)
	}
}

// partials answers once, showing each of its partials first.
type partials struct {
	shows []string
	resp  llm.Response
}

func (p *partials) Generate(_ context.Context, _ llm.Request, partial func(otogi.Message) error) (llm.Response, error) {
	for _, s := range p.shows {
		if partial != nil {
			if err := partial(otogi.TextMessage(s)); err != nil {
				return llm.Response{}, err
			}
		}
	}
	return p.resp, nil
}

// A streamed reply's @s are recorded once, from what it sent: not from
// its updates, which may stop at half a name.
func TestStreamedMentionsAreRecordedOnce(t *testing.T) {
	h := newHarness(t)
	h.mustHandle(h.message("Bo", "a"))
	h.mustHandle(h.message("Bob", "b"))
	stream := &partials{shows: []string{"@Bo", "@Bob h"}, resp: answer("@Bob hi")}
	h.m.byName["otogi"].provider = stream
	h.mustHandle(h.message("Carol", "otogi, who?"))
	if len(h.streams[0].updates) == 0 {
		t.Fatal("the reply did not stream")
	}
	if got, _ := h.lastReply()["mentions"].([]mentionRecord); !slices.Equal(got, []mentionRecord{{"Bob", "user:Bob"}}) {
		t.Errorf("recorded mentions %v", got)
	}
}
