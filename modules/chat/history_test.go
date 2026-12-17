package chat

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// historian is an agent with history, shown context recent messages.
func historian(context int) ProfileConfig {
	return ProfileConfig{Name: "otogi", Label: "Otogi", Keywords: []string{"otogi"}, Provider: "otogi", Model: "m", Context: &context, History: &HistoryConfig{}}
}

// readingChat is the model calling read_chat with args.
func readingChat(args map[string]any) llm.Response {
	raw, _ := json.Marshal(args)
	return llm.Response{Turn: llm.Turn{Role: llm.RoleModel, Calls: []llm.Call{{ID: "h", Name: historyTool, Args: raw}}}, Finish: llm.FinishToolCalls}
}

// readChat is what the agent's read_chat calls gave it, in order: the
// messages, or "error: " and the error it was told.
func readChat(t *testing.T, h *harness) []string {
	t.Helper()
	var out []string
	for _, rec := range toolRecords(h) {
		if rec["function"] != historyTool {
			continue
		}
		if e, ok := rec["error"].(string); ok {
			out = append(out, "error: "+e)
			continue
		}
		var res struct {
			Messages string `json:"messages"`
		}
		if err := json.Unmarshal(rec["result"].(json.RawMessage), &res); err != nil {
			t.Fatal(err)
		}
		out = append(out, res.Messages)
	}
	return out
}

// histLine is the line read_chat returns for e, of text.
func histLine(e otogi.Event, text string) string {
	return fmt.Sprintf(`<msg time="%s" from="%s">%s</msg>`, minute(e.OccurredAt), e.Actor.Name, text)
}

// chatted has the chat say each of lines, "Name: text", and returns them.
func (h *harness) chatted(lines ...string) []otogi.Event {
	h.t.Helper()
	var out []otogi.Event
	for _, l := range lines {
		who, text, _ := strings.Cut(l, ": ")
		e := h.message(who, text)
		h.mustHandle(e)
		out = append(out, e)
	}
	return out
}

// lines joins rows as read_chat does.
func lines(rows ...string) string { return strings.Join(rows, "\n") }

// read_chat finds the messages before the recent ones that contain any of
// its words, either case for Latin letters, each with one on either side, a
// line of "…" between those apart; the recent messages and the message to
// answer are not read.
func TestReadChatByWords(t *testing.T) {
	t.Parallel()
	h := newHarness(t, historian(3))
	es := h.chatted("Alice: GTA6 trailer is out", "Bob: nice", "Carol: lunch?", "Dave: sure", "Erin: gta6 is late", "Frank: ok", "Gina: so",
		"Hank: a", "Ivy: GTA6 again", "Jack: c")
	h.llm["otogi"].responses = []llm.Response{readingChat(map[string]any{"words": []string{"GTA6", "nowhere"}}), answer("ok")}
	h.mustHandle(h.message("Alice", "otogi what about gta6?"))
	want := lines(histLine(es[0], "GTA6 trailer is out"), histLine(es[1], "nice"), "…",
		histLine(es[3], "sure"), histLine(es[4], "gta6 is late"), histLine(es[5], "ok"))
	if got := readChat(t, h); len(got) != 1 || got[0] != want {
		t.Fatalf("read %q\nwant %q", got, want)
	}
}

// who picks by part of the sender's name, either case for Latin letters;
// with words, a message must match both.
func TestReadChatByWho(t *testing.T) {
	t.Parallel()
	h := newHarness(t, historian(1))
	es := h.chatted("Alice: tea please", "Bob: tea for me too", "Alice: and cake", "Carol: x")
	h.llm["otogi"].responses = []llm.Response{
		readingChat(map[string]any{"who": "ALI", "words": []string{"tea"}}),
		readingChat(map[string]any{"who": "alice"}),
		answer("ok"),
	}
	h.mustHandle(h.message("Bob", "otogi what did Alice want?"))
	want := []string{
		lines(histLine(es[0], "tea please"), histLine(es[1], "tea for me too")),
		lines(histLine(es[0], "tea please"), histLine(es[1], "tea for me too"), histLine(es[2], "and cake")),
	}
	got := readChat(t, h)
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("read %q\nwant %q", got, want)
	}
}

// from and to read the messages in between, in a row: to includes its
// whole minute, and the messages around a match stay in the range.
func TestReadChatByTime(t *testing.T) {
	t.Parallel()
	h := newHarness(t, historian(1))
	es := h.chatted("Alice: one", "Bob: two")
	late := h.message("Carol", "three", func(e *otogi.Event) { e.OccurredAt = e.OccurredAt.Add(30 * time.Second) })
	h.mustHandle(late)
	es = append(es, late)
	es = append(es, h.chatted("Dave: four", "Erin: five", "Frank: six")...)
	at := func(i int) string { return minute(es[i].OccurredAt) }
	h.llm["otogi"].responses = []llm.Response{
		readingChat(map[string]any{"from": at(1), "to": at(2)}),
		readingChat(map[string]any{"to": at(1)}),
		readingChat(map[string]any{"from": at(3)}),
		readingChat(map[string]any{"from": at(1), "to": at(3), "words": []string{"one", "four"}}),
		answer("ok"),
	}
	h.mustHandle(h.message("Alice", "otogi what happened?"))
	want := []string{
		lines(histLine(es[1], "two"), histLine(es[2], "three")),
		lines(histLine(es[0], "one"), histLine(es[1], "two")),
		lines(histLine(es[3], "four"), histLine(es[4], "five")),
		lines(histLine(es[2], "three"), histLine(es[3], "four")),
	}
	got := readChat(t, h)
	if len(got) != len(want) {
		t.Fatalf("read %q\nwant %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("read %d: %q\nwant %q", i, got[i], want[i])
		}
	}
}

// Past history.lines, the newest lines are returned, ending with the minute
// to read on from: read on from it, nothing is left out.
func TestReadChatReadsOn(t *testing.T) {
	t.Parallel()
	p := historian(1)
	p.History.Lines = 3
	h := newHarness(t, p)
	es := h.chatted("A: x1", "B: x2", "C: x3", "D: x4", "E: x5", "F: x6", "G: recent")
	h.llm["otogi"].responses = []llm.Response{
		readingChat(map[string]any{"words": []string{"x"}}),
		readingChat(map[string]any{"words": []string{"x"}, "to": minute(es[3].OccurredAt)}),
		readingChat(map[string]any{"words": []string{"x"}, "to": minute(es[1].OccurredAt)}),
		answer("ok"),
	}
	h.mustHandle(h.message("A", "otogi what did we say?"))
	readOn := func(e otogi.Event) string {
		return fmt.Sprintf("(That is the most one read returns: to read on, ask again with to %q.)", minute(e.OccurredAt))
	}
	want := []string{
		lines(histLine(es[3], "x4"), histLine(es[4], "x5"), histLine(es[5], "x6"), readOn(es[3])),
		lines(histLine(es[1], "x2"), histLine(es[2], "x3"), histLine(es[3], "x4"), readOn(es[1])),
		lines(histLine(es[0], "x1"), histLine(es[1], "x2")),
	}
	got := readChat(t, h)
	if len(got) != len(want) {
		t.Fatalf("read %q\nwant %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("read %d: %q\nwant %q", i, got[i], want[i])
		}
	}
}

// Of messages sent the same moment, those the recent messages leave out
// are the ones read_chat reads: each is shown exactly once.
func TestReadChatSplitsAMomentOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t, historian(2))
	h.chatted("Alice: before")
	at := h.clock().Add(time.Minute)
	// Their source IDs out of the order they arrive in, so neither order
	// of arrival is theirs.
	for i, s := range []string{"Bob: s1", "Carol: s2", "Dave: s3", "Erin: s4"} {
		who, text, _ := strings.Cut(s, ": ")
		id := otogi.SourceEventID([]string{"x-b", "x-d", "x-a", "x-c"}[i])
		h.mustHandle(h.message(who, text, func(e *otogi.Event) { e.OccurredAt, e.SourceID = at, id }))
	}
	h.llm["otogi"].responses = []llm.Response{readingChat(map[string]any{"words": []string{"s1", "s2", "s3", "s4"}}), answer("ok")}
	h.mustHandle(h.message("Alice", "otogi who spoke?"))
	got := readChat(t, h)
	if len(got) != 1 {
		t.Fatalf("read %q", got)
	}
	shown := lastUserText(h.llm["otogi"].requests[0]) + "\n" + got[0]
	for _, s := range []string{`from="Bob">s1</msg>`, `from="Carol">s2</msg>`, `from="Dave">s3</msg>`, `from="Erin">s4</msg>`} {
		if n := strings.Count(shown, s); n != 1 {
			t.Errorf("%q shown %d times:\n%s", s, n, shown)
		}
	}
}

// With no recent messages, read_chat reads those before the message to
// answer.
func TestReadChatWithoutContext(t *testing.T) {
	t.Parallel()
	h := newHarness(t, historian(0))
	es := h.chatted("Alice: hi tea", "Bob: x")
	h.llm["otogi"].responses = []llm.Response{readingChat(map[string]any{"words": []string{"tea"}}), answer("ok")}
	h.mustHandle(h.message("Carol", "otogi tea?"))
	if got, want := readChat(t, h), lines(histLine(es[0], "hi tea"), histLine(es[1], "x")); len(got) != 1 || got[0] != want {
		t.Fatalf("read %q\nwant %q", got, want)
	}
}

// When every recent message came after the message to answer, read_chat
// reads before that message, not before the first recent one: the message
// to answer is not read back.
func TestReadChatBeforeTheMessageToAnswer(t *testing.T) {
	t.Parallel()
	h := newHarness(t, historian(2))
	es := h.chatted("Alice: tea one", "Bob: x")
	asked := h.message("Carol", "otogi tea?")
	h.chatted("Dave: tea later", "Erin: y")
	h.llm["otogi"].responses = []llm.Response{readingChat(map[string]any{"words": []string{"tea"}}), answer("ok")}
	h.mustHandle(asked)
	if got, want := readChat(t, h), lines(histLine(es[0], "tea one"), histLine(es[1], "x")); len(got) != 1 || got[0] != want {
		t.Fatalf("read %q\nwant %q", got, want)
	}
}

// Shown context messages, all of them after the message to answer, the agent
// reads from before the first of them: the messages between come back, the
// one it answers does not, and the note gives the first one's time.
func TestReadChatBetweenTheMessageToAnswerAndTheRecent(t *testing.T) {
	t.Parallel()
	h := newHarness(t, historian(2))
	es := h.chatted("Alice: tea one", "Bob: x")
	asked := h.message("Carol", "otogi tea?")
	later := h.chatted("Dave: tea mid", "Erin: y", "Frank: z")
	h.llm["otogi"].responses = []llm.Response{readingChat(map[string]any{"words": []string{"tea"}}), answer("ok")}
	h.mustHandle(asked)
	want := lines(histLine(es[0], "tea one"), histLine(es[1], "x"), "…", histLine(later[0], "tea mid"))
	if got := readChat(t, h); len(got) != 1 || got[0] != want {
		t.Fatalf("read %q\nwant %q", got, want)
	}
	note := "(The chat before " + later[1].OccurredAt.In(time.Local).Format("15:04") + " is not in front of you."
	if turn := lastUserText(h.llm["otogi"].requests[0]); !strings.Contains(turn, note) {
		t.Errorf("turn %q", turn)
	}
}

// read_chat reads neither deleted messages nor other chats'.
func TestReadChatLeavesOut(t *testing.T) {
	t.Parallel()
	h := newHarness(t, historian(1))
	h.host.lists[[2]string{"otogi", "telegram:chat:2"}] = "test"
	gone := h.message("Alice", "tea secret")
	h.mustHandle(gone)
	h.mustHandle(otogi.Event{Platform: "telegram", Account: "main", Conversation: otogi.Conversation{ID: "chat:1", Kind: otogi.ConversationGroup}, SourceID: gone.SourceID, Action: otogi.ActionMessageDeleted})
	h.mustHandle(h.message("Bob", "tea elsewhere", inChat("chat:2")))
	es := h.chatted("Carol: tea here", "Dave: tea recent")
	h.llm["otogi"].responses = []llm.Response{readingChat(map[string]any{"words": []string{"tea"}}), answer("ok")}
	h.mustHandle(h.message("Erin", "otogi tea?"))
	if got, want := readChat(t, h), histLine(es[0], "tea here"); len(got) != 1 || got[0] != want {
		t.Fatalf("read %q\nwant %q", got, want)
	}
}

// The agent's own messages read as in the recent messages: by its title,
// marked as an agent's, without its label; who finds them by that title.
func TestReadChatShowsTheAgent(t *testing.T) {
	t.Parallel()
	h := newHarness(t, historian(1))
	h.llm["otogi"].responses = []llm.Response{answer("hello"), readingChat(map[string]any{"who": "OTOGI"}), answer("ok")} // by request
	h.mustHandle(h.message("Alice", "otogi hi"))
	h.echo(h.streams[0])
	h.chatted("Bob: x", "Carol: y")
	h.mustHandle(h.message("Alice", "otogi what did you say?"))
	got := readChat(t, h)
	if len(got) != 1 || !strings.Contains(got[0], `from="Otogi" by="agent">hello</msg>`) || strings.Contains(got[0], "**") {
		t.Fatalf("read %q", got)
	}
}

// Media reads as the chat shows it, its description searched, with no ID,
// and what people wrote reads escaped.
func TestReadChatSearchesDescriptions(t *testing.T) {
	t.Parallel()
	p := historian(1)
	p.Media = &MediaConfig{}
	h, _ := newExamineHarness(t, p)
	h.mustHandle(h.message("Alice", "<b>&", withParts("<b>&", photo("tank"))))
	h.chatted("Bob: x")
	h.llm["otogi"].responses = []llm.Response{readingChat(map[string]any{"words": []string{"TANK"}}), answer("ok")}
	h.mustHandle(h.message("Carol", "otogi what was the picture?"))
	got := readChat(t, h)
	if len(got) != 1 || !strings.Contains(got[0], `from="Alice">&lt;b&gt;&amp; <photo>a tank</photo></msg>`) || strings.Contains(got[0], " id=") {
		t.Fatalf("read %q", got)
	}
}

// When nothing matches, read_chat says up to when it read; asked only
// about the recent messages, from after the first of them, it says so. From
// the very moment of the first, it reads: others sent then may come before
// it.
func TestReadChatFindsNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t, historian(1))
	es := h.chatted("Alice: a", "Bob: b", "Carol: c")
	at := func(i int) string { return minute(es[i].OccurredAt) }
	h.llm["otogi"].responses = []llm.Response{
		readingChat(map[string]any{"words": []string{"zzz"}}),
		readingChat(map[string]any{"words": []string{"zzz"}, "from": at(0), "to": at(0)}),
		readingChat(map[string]any{"from": at(2)}),
		readingChat(map[string]any{"from": minute(es[2].OccurredAt.Add(time.Minute))}),
		answer("ok"),
	}
	h.mustHandle(h.message("Alice", "otogi zzz?"))
	want := []string{
		"(No message before " + at(2) + " matches.)",
		"(No message from " + at(0) + " up to " + at(0) + " matches.)",
		"(No message from " + at(2) + " before " + at(2) + " matches.)",
		"(Messages from " + minute(es[2].OccurredAt.Add(time.Minute)) + " on are among the recent ones you are shown.)",
	}
	got := readChat(t, h)
	if len(got) != len(want) {
		t.Fatalf("read %q\nwant %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("read %d: %q, want %q", i, got[i], want[i])
		}
	}
}

// Arguments read_chat cannot use are refused, saying what is wrong.
func TestReadChatRefuses(t *testing.T) {
	t.Parallel()
	for args, want := range map[string]string{
		`{}`:                      "give words, from, to, or who",
		`{"words": []}`:           "give words, from, to, or who",
		`{"words": ["a", ""]}`:    "a word is empty",
		`{"who": ""}`:             "who is empty",
		`{"from": "12-07 14:00"}`: `from: want a minute as "2026-12-07 14:00"`,
		`{"to": "2026-12-07"}`:    `to: want a minute as "2026-12-07 14:00"`,
		`{"from": "2026-12-07 14:01", "to": "2026-12-07 14:00"}`: "from is after to",
	} {
		if _, err := historyQueryOf(json.RawMessage(args)); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %q", args, err, want)
		}
	}
	if _, err := historyQueryOf(json.RawMessage(`{"from": "2026-12-07 14:00", "to": "2026-12-07 14:00"}`)); err != nil {
		t.Errorf("one minute: %v", err)
	}
}

// An agent with history is offered read_chat, its system prompt says
// read_chat reads the messages before <chat>, and, when its recent messages
// fill context, its turn ends with a note that the chat before the first of
// them is not in front of it; the thread keeps the turn without the note.
// Another agent sees none of these.
func TestReadChatOffered(t *testing.T) {
	t.Parallel()
	two := 2
	h := newHarness(t, historian(2), ProfileConfig{Name: "sol", Keywords: []string{"sol"}, Provider: "sol", Model: "m", Context: &two})
	es := h.chatted("Alice: a", "Bob: b", "Carol: c")
	h.mustHandle(h.message("Alice", "otogi hi"))
	h.mustHandle(h.message("Alice", "sol hi"))
	noteAt := func(at time.Time) string {
		return "(The chat before " + at.In(time.Local).Format("15:04") + " is not in front of you. Read what you need from it with read_chat.)"
	}
	if req := h.llm["otogi"].requests[0]; !offers(req, historyTool) || !strings.Contains(req.System, aboutHistory) || !strings.HasSuffix(lastUserText(req), noteAt(es[1].OccurredAt)) {
		t.Errorf("otogi: offered %v, turn %q", offers(req, historyTool), lastUserText(req))
	}
	if req := h.llm["sol"].requests[0]; offers(req, historyTool) || strings.Contains(req.System, historyTool) || strings.Contains(lastUserText(req), "not in front of you") {
		t.Errorf("sol: offered %v, turn %q", offers(req, historyTool), lastUserText(req))
	}
	h.mustHandle(h.message("Bob", "and you?", replyingTo("agent-1")))
	if next := h.llm["otogi"].requests[1]; len(next.Turns) < 2 || strings.Contains(next.Turns[0].Content.PlainText(), "not in front of you") {
		t.Errorf("the thread kept the note: %+v", next.Turns)
	}

	few := newHarness(t, historian(5))
	few.chatted("Alice: a")
	few.mustHandle(few.message("Bob", "otogi hi"))
	if req := few.llm["otogi"].requests[0]; !offers(req, historyTool) || strings.Contains(lastUserText(req), "not in front of you") {
		t.Errorf("a chat of fewer messages than context: offered %v, turn %q", offers(req, historyTool), lastUserText(req))
	}

	none := newHarness(t, historian(0))
	none.chatted("Alice: a")
	asked := none.message("Bob", "otogi hi")
	none.mustHandle(asked)
	if req := none.llm["otogi"].requests[0]; !strings.HasSuffix(lastUserText(req), noteAt(asked.OccurredAt)) {
		t.Errorf("no recent messages: turn %q", lastUserText(req))
	}
}

func TestHistorySettings(t *testing.T) {
	t.Parallel()
	providers := func(string) (llm.Provider, error) { return &provider{}, nil }
	profile := func(hc *HistoryConfig) []ProfileConfig {
		return []ProfileConfig{{Name: "a", Keywords: []string{"a"}, Provider: "gemini", Model: "m", History: hc}}
	}
	for _, c := range []struct {
		hc   *HistoryConfig
		want int
	}{{nil, 0}, {&HistoryConfig{}, 40}, {&HistoryConfig{Lines: 7}, 7}} {
		m, err := New(Config{Profiles: profile(c.hc)}, providers, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := m.profiles[0].history; got != c.want {
			t.Errorf("%+v: %d lines, want %d", c.hc, got, c.want)
		}
	}
	_, err := New(Config{Profiles: profile(&HistoryConfig{Lines: -1})}, providers, nil)
	var se *otogi.SettingError
	if !errors.As(err, &se) || se.Path != "profiles[0].history.lines" {
		t.Errorf("err %v, want a refusal at profiles[0].history.lines", err)
	}
}
