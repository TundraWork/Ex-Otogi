package chat

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// paragraphed is answer for a text that needs escaping in JSON, as paragraphs do.
func paragraphed(text string) llm.Response {
	r := answer(text)
	data, _ := json.Marshal(text)
	r.Turn.Native = &llm.Native{Provider: "fake", Data: data}
	return r
}

func splitter(maxParts int) ProfileConfig {
	none := otogi.Duration(0)
	return ProfileConfig{Name: "otogi", Label: "Otogi", Keywords: []string{"otogi"}, Provider: "otogi", Model: "m", System: "Be kind.", Split: &SplitConfig{MaxParts: maxParts, PauseMin: &none, PauseMax: &none}}
}

// With split, the stream shows the reply's first paragraph, with the label
// and the quote, while it is written and when it closes; each paragraph
// after goes as a message of its own, on the stream's slot.2 and on, without
// either. All of them carry the thread on.
func TestSplitSendsAParagraphAMessage(t *testing.T) {
	t.Parallel()
	h := newHarness(t, splitter(3))
	h.llm["otogi"].responses = []llm.Response{paragraphed("Hi Alice!\n\nHow are you?\n \n\nBye."), answer("Fine.")}
	h.mustHandle(h.message("Alice", "otogi, hi"))
	s := h.streams[0]
	if len(s.updates) != 1 || s.updates[0] != "Otogi\nHi Alice!" {
		t.Errorf("updates %q, want the first paragraph alone", s.updates)
	}
	if s.final.PlainText() != "Otogi\nHi Alice!" || len(s.final.Relations) != 1 {
		t.Fatalf("first message %q %+v", s.final.PlainText(), s.final.Relations)
	}
	if len(h.sends) != 2 {
		t.Fatalf("sent %+v, want the two paragraphs after", h.sends)
	}
	for i, want := range []sentEffect{{slot: "reply.2", msg: otogi.TextMessage("How are you?")}, {slot: "reply.3", msg: otogi.TextMessage("Bye.")}} {
		if got := h.sends[i]; got.slot != want.slot || got.msg.PlainText() != want.msg.PlainText() || len(got.msg.Relations) != 0 {
			t.Errorf("send %d: %s %q %+v, want %s %q unquoted", i, got.slot, got.msg.PlainText(), got.msg.Relations, want.slot, want.msg.PlainText())
		}
	}
	if refs := payloadOf(h.host.records[len(h.host.records)-1])["messages"]; len(refs.([]otogi.EventRef)) != 3 {
		t.Fatalf("recorded messages %+v, want 3", refs)
	}
	h.mustHandle(h.message("Bob", "and you?", replyingTo("agent-3")))
	if req := h.llm["otogi"].requests[1]; len(req.Turns) != 3 || req.Turns[1].Content.PlainText() != "Hi Alice!\n\nHow are you?\n \n\nBye." {
		t.Fatalf("a reply to the last paragraph did not carry the thread on: %+v", req.Turns)
	}
}

// A reply of one paragraph, more than max_parts, or with code, a table, a
// list, or a heading goes as one message.
func TestSplitLeavesAReplyWhole(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"one paragraph":  "Hi Alice!\nHow are you?",
		"too many":       "One.\n\nTwo.\n\nThree.\n\nFour.",
		"a list":         "Two things:\n\n- tea\n- cake",
		"numbered":       "Steps:\n\n1、boil\n2、pour",
		"code":           "Run:\n\n```\ngo test\n```",
		"a table":        "Prices:\n\n| tea | 3 |",
		"a heading":      "# Tea\n\nGreen is best.",
		"numbered, dots": "Steps:\n\n1. boil",
	} {
		h := newHarness(t, splitter(3))
		h.llm["otogi"].responses = []llm.Response{paragraphed(text)}
		h.mustHandle(h.message("Alice", "otogi, hi"))
		if got := h.streams[0].final.PlainText(); got != "Otogi\n"+text || len(h.sends) != 0 {
			t.Errorf("%s: sent %q and %d more", name, got, len(h.sends))
		}
	}
}

// A reply with formatting goes as one message, its formatting kept: a
// paragraph sent on its own is plain text.
func TestSplitLeavesAFormattedReplyWhole(t *testing.T) {
	t.Parallel()
	h := newHarness(t, splitter(3))
	r := paragraphed("Tea is **best**.\n\nBye.")
	r.Turn.Content = otogi.TextMessage("Tea is best.\n\nBye.")
	r.Turn.Content.Parts[0].Annotations = []otogi.Annotation{{Offset: 7, Length: 4, Kind: otogi.AnnotationBold}}
	h.llm["otogi"].responses = []llm.Response{r}
	h.mustHandle(h.message("Alice", "otogi, hi"))
	final := h.streams[0].final
	if final.PlainText() != "Otogi\nTea is best.\n\nBye." || len(h.sends) != 0 {
		t.Fatalf("sent %q and %d more", final.PlainText(), len(h.sends))
	}
	if !slices.ContainsFunc(final.Parts[0].Annotations, func(a otogi.Annotation) bool {
		return a.Kind == otogi.AnnotationBold && final.Parts[0].Text[a.Offset:a.Offset+a.Length] == "best"
	}) {
		t.Errorf("formatting lost: %+v", final.Parts[0].Annotations)
	}
}

// The @s of each paragraph that went out are recorded with the reply's.
func TestSplitRecordsMentionsOfEachParagraph(t *testing.T) {
	t.Parallel()
	h := newHarness(t, splitter(3))
	h.llm["otogi"].responses = []llm.Response{paragraphed("Hi!\n\n@Alice how are you?")}
	h.mustHandle(h.message("Alice", "otogi, hi"))
	if len(h.sends) != 1 || len(mentionsIn(h.sends[0].msg)) != 1 {
		t.Fatalf("sends %+v, want the second paragraph with its @", h.sends)
	}
	if got, _ := h.lastReply()["mentions"].([]mentionRecord); !slices.Equal(got, []mentionRecord{{"Alice", "user:Alice"}}) {
		t.Errorf("recorded mentions %v", got)
	}
}

// A paragraph that does not go stops the reply there: the chat keeps what
// went out, and the reply records the failure.
func TestSplitStopsAtAFailedParagraph(t *testing.T) {
	t.Parallel()
	h := newHarness(t, splitter(3))
	h.sendErr, h.failSlot = errors.New("flood"), "reply.2"
	h.llm["otogi"].responses = []llm.Response{paragraphed("One.\n\nTwo.\n\nThree.")}
	if err := h.handle(h.message("Alice", "otogi, hi")); err == nil {
		t.Fatal("no error")
	}
	if len(h.sends) != 0 || len(h.replies) != 1 || h.streams[0].final.PlainText() != "Otogi\nOne." {
		t.Fatalf("sent %+v, tried %q", h.sends, h.replies)
	}
	r := h.host.records[len(h.host.records)-1]
	if r.Kind != "chat.reply" || r.Outcome != "error" || len(payloadOf(r)["messages"].([]otogi.EventRef)) != 1 {
		t.Fatalf("record %s %s %+v", r.Kind, r.Outcome, payloadOf(r)["messages"])
	}
}

// Before each paragraph after the first, a pause as if typing it: from
// pause_min, rising evenly with its characters to pause_max at 100.
func TestSplitPause(t *testing.T) {
	t.Parallel()
	s := &splitOf{maxParts: 3, pauseMin: 500 * time.Millisecond, pauseMax: 3 * time.Second}
	for text, want := range map[string]time.Duration{
		"":                       500 * time.Millisecond,
		"Bye.":                   600 * time.Millisecond,
		"好的，那就这样吧":               700 * time.Millisecond,
		strings.Repeat("字", 50):  1750 * time.Millisecond,
		strings.Repeat("字", 100): 3 * time.Second,
		strings.Repeat("字", 300): 3 * time.Second,
	} {
		if got := s.pauseBefore(otogi.TextMessage(text)); got != want {
			t.Errorf("%d characters: %s, want %s", len([]rune(text)), got, want)
		}
	}
	if got := (&splitOf{}).pauseBefore(otogi.TextMessage("Bye.")); got != 0 {
		t.Errorf("pauses of 0: %s", got)
	}
}

func TestSplitSettings(t *testing.T) {
	t.Parallel()
	providers := func(string) (llm.Provider, error) { return &provider{}, nil }
	profile := func(sc SplitConfig) []ProfileConfig {
		return []ProfileConfig{{Name: "a", Keywords: []string{"a"}, Provider: "gemini", Model: "m", Split: &sc}}
	}
	m, err := New(Config{Profiles: profile(SplitConfig{})}, providers, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.profiles[0].split; got == nil || got.maxParts != 3 || got.pauseMin != 500*time.Millisecond || got.pauseMax != 3*time.Second {
		t.Fatalf("defaults %+v", got)
	}
	negative, one, two := otogi.Duration(-time.Second), otogi.Duration(time.Second), otogi.Duration(2*time.Second)
	for name, c := range map[string]struct {
		sc   SplitConfig
		path string
	}{
		"one part":         {SplitConfig{MaxParts: 1}, "profiles[0].split.max_parts"},
		"negative pause":   {SplitConfig{PauseMin: &negative}, "profiles[0].split.pause_min"},
		"min past the max": {SplitConfig{PauseMin: &two, PauseMax: &one}, "profiles[0].split.pause_min"},
	} {
		_, err := New(Config{Profiles: profile(c.sc)}, providers, nil)
		var se *otogi.SettingError
		if !errors.As(err, &se) || se.Path != c.path {
			t.Errorf("%s: err %v, want a refusal at %s", name, err, c.path)
		}
	}
}
