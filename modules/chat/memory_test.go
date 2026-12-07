package chat

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

var chat1 = otogi.Destination{Platform: "telegram", Account: "main", Conversation: "chat:1"}

// newMemoryHarness starts one agent that sees context messages and keeps
// a memory with mc, its model answering with the given texts in turn.
func newMemoryHarness(t *testing.T, mc MemoryConfig, context int, answers ...string) *harness {
	t.Helper()
	h := newHarness(t, ProfileConfig{Name: "otogi", Keywords: []string{"otogi"}, Provider: "otogi", Model: "m", Context: ptr(context), Memory: &mc})
	mem := h.llm[mc.Provider]
	if mem == nil {
		t.Fatalf("no provider %q", mc.Provider)
	}
	mem.responses = nil
	for _, a := range answers {
		mem.responses = append(mem.responses, answer(a))
	}
	return h
}

// chatter has who say n numbered lines in chat:1, prefixed.
func (h *harness) chatter(who, prefix string, n int, mods ...func(*otogi.Event)) {
	h.t.Helper()
	for i := 1; i <= n; i++ {
		h.mustHandle(h.message(who, fmt.Sprintf("%s%d", prefix, i), mods...))
	}
}

func inChat(id otogi.ConversationID) func(*otogi.Event) {
	return func(e *otogi.Event) { e.Conversation.ID = id }
}

func (h *harness) remember() {
	h.t.Helper()
	if err := h.m.remember(context.Background(), nil); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) book(to otogi.Destination) []memoryEntry {
	h.t.Helper()
	b, err := h.m.store.book(context.Background(), "otogi", to)
	if err != nil {
		h.t.Fatal(err)
	}
	return b
}

func (h *harness) memoryRecords() []otogi.Record {
	h.host.mu.Lock()
	defer h.host.mu.Unlock()
	var out []otogi.Record
	for _, r := range h.host.records {
		if r.Kind == "chat.memory" {
			out = append(out, r)
		}
	}
	return out
}

func payloadOf(r otogi.Record) map[string]any {
	p, _ := r.Payload.(map[string]any)
	return p
}

// section is what a memory request says under header, up to the next
// header.
func section(req llm.Request, header string) string {
	text := lastUserText(req)
	_, after, ok := strings.Cut(text, header)
	if !ok {
		return ""
	}
	for _, next := range []string{memoryNowHeader, memoryBeforeHeader, memoryBatchHeader, memoryAfterHeader} {
		if i := strings.Index(after, next); i >= 0 {
			after = after[:i]
		}
	}
	return after
}

func TestMemoryTakesWhatTheAgentNoLongerSees(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 5, "+ p1 | person | Alice drinks tea every morning")
	mem := h.llm["mem"]
	h.chatter("Alice", "line ", 24)
	h.remember()
	if len(mem.requests) != 0 {
		t.Fatalf("19 messages out of sight were taken: %d requests", len(mem.requests))
	}
	h.chatter("Bob", "more ", 1)
	h.remember()
	if len(mem.requests) != 1 {
		t.Fatalf("requests %d, want 1", len(mem.requests))
	}
	req := mem.requests[0]
	if req.Model != "mm" || req.Thinking != "minimal" {
		t.Errorf("model %q thinking %q, want mm and minimal", req.Model, req.Thinking)
	}
	batch, later := section(req, memoryBatchHeader), section(req, memoryAfterHeader)
	if !strings.Contains(batch, "line 1\n") || !strings.Contains(batch, "line 20") || strings.Contains(batch, "line 21") {
		t.Errorf("batch is not lines 1 to 20:\n%s", batch)
	}
	if !strings.Contains(later, "line 21") || !strings.Contains(later, "more 1") {
		t.Errorf("later messages are not what the agent still sees:\n%s", later)
	}
	if !strings.Contains(batch, "Alice (p1)") {
		t.Errorf("senders are not tagged:\n%s", batch)
	}
	b := h.book(chat1)
	if len(b) != 1 || b[0].Text != "Alice drinks tea every morning" || b[0].People["user:Alice"] != "Alice" {
		t.Fatalf("book %+v", b)
	}
	recs := h.memoryRecords()
	if len(recs) != 1 || recs[0].Outcome != "ok" || payloadOf(recs[0])["action"] != "consolidate" || !strings.Contains(fmt.Sprint(payloadOf(recs[0])["added"]), "Alice drinks tea") {
		t.Fatalf("records %+v", recs)
	}
	h.remember()
	if len(mem.requests) != 1 {
		t.Fatalf("the same messages were taken again: %d requests", len(mem.requests))
	}
}

func TestMemoryTakesWhatIsAboutToBePruned(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 5, "none")
	mem := h.llm["mem"]
	h.chatter("Alice", "line ", 3)
	h.remember()
	if len(mem.requests) != 0 {
		t.Fatalf("messages in sight were taken: %d requests", len(mem.requests))
	}
	h.now = h.now.Add(30*24*time.Hour - 12*time.Hour)
	h.remember()
	if len(mem.requests) != 1 || !strings.Contains(section(mem.requests[0], memoryBatchHeader), "line 3") {
		t.Fatalf("messages about to be pruned were not taken: %d requests", len(mem.requests))
	}
	if len(h.book(chat1)) != 0 {
		t.Error("none changed the book")
	}
}

// The agent's own lines reach its memory as said shows them: by its title,
// without the label its reply showed first, as the platform echoed it.
func TestMemoryReadsTheAgentsLinesAsSaid(t *testing.T) {
	mc := MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}
	h := newHarness(t, ProfileConfig{Name: "otogi", Label: "Otogi", Keywords: []string{"otogi"}, Provider: "otogi", Model: "m", Context: ptr(5), Memory: &mc})
	mem := h.llm["mem"]
	mem.responses = []llm.Response{answer("none")}
	h.mustHandle(h.message("Alice", "otogi hi"))
	said := h.streams[0]
	if got := said.final.PlainText(); got != "Otogi\nhello" {
		t.Fatalf("sent %q", got)
	}
	h.echo(said)
	h.chatter("Bob", "line ", 23)
	h.remember()
	if len(mem.requests) != 1 {
		t.Fatalf("requests %d, want 1", len(mem.requests))
	}
	batch := section(mem.requests[0], memoryBatchHeader)
	if !strings.Contains(batch, "Otogi (this account): hello") || strings.Contains(batch, "**") {
		t.Fatalf("the agent's line in the batch:\n%s", batch)
	}
	if !strings.Contains(mem.requests[0].System, "Lines from Otogi (this account) are what Otogi said.") {
		t.Fatalf("system %q", mem.requests[0].System)
	}
}

func TestMemoryOnlyInTheAgentsChats(t *testing.T) {
	h := newHarness(t,
		ProfileConfig{Name: "otogi", Keywords: []string{"otogi"}, Provider: "otogi", Model: "m", Context: ptr(0), Memory: &MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}},
		ProfileConfig{Name: "other", Keywords: []string{"other"}, Provider: "other", Model: "m"})
	h.host.lists[[2]string{"other", "telegram:chat:2"}] = "test"
	h.chatter("Alice", "elsewhere ", 25, inChat("chat:2"))
	h.remember()
	if n := len(h.llm["mem"].requests); n != 0 {
		t.Fatalf("a chat the agent does not serve was taken: %d requests", n)
	}
}

func TestMemoryLeavesOutDeletedMessages(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0, "none")
	h.chatter("Alice", "line ", 20)
	h.mustHandle(otogi.Event{Platform: "telegram", Account: "main", Conversation: otogi.Conversation{ID: "chat:1", Kind: otogi.ConversationGroup}, SourceID: "m3", Action: otogi.ActionMessageDeleted})
	h.chatter("Alice", "again ", 1)
	h.remember()
	batch := section(h.llm["mem"].requests[0], memoryBatchHeader)
	if strings.Contains(batch, "line 3\n") || !strings.Contains(batch, "again 1") {
		t.Fatalf("batch:\n%s", batch)
	}
}

func TestMemoryOperations(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0,
		"+ p1 | person | Alice drinks tea\n+ p1 p2 | Person | Alice and Bob share a cat",
		"~ 1 | Alice drinks green tea\n- 2\n- 99\n+ p9 | person | nobody\nsomething else\n+ p1 | hobby | Alice knits",
		"none")
	h.chatter("Alice", "a", 10)
	h.chatter("Bob", "b", 10)
	h.remember()
	b := h.book(chat1)
	if len(b) != 2 || b[1].People["user:Bob"] != "Bob" || b[1].People["user:Alice"] != "Alice" || b[1].Class != "person" || b[1].HalfLife != 90 || !b[1].Reviewed.Equal(h.now) {
		t.Fatalf("book %+v", b)
	}
	if !strings.Contains(section(h.llm["mem"].requests[0], memoryNowHeader), "(empty)") {
		t.Error("an empty book is not said to be empty")
	}
	h.chatter("Alice", "c", 20)
	h.remember()
	now := section(h.llm["mem"].requests[1], memoryNowHeader)
	if !strings.Contains(now, "1. [2026-") || !strings.Contains(now, ", person] Alice drinks tea") {
		t.Errorf("the book is not numbered in the request:\n%s", now)
	}
	b = h.book(chat1)
	if len(b) != 1 || b[0].Text != "Alice drinks green tea" {
		t.Fatalf("book %+v", b)
	}
	rec := h.memoryRecords()[1]
	for _, want := range []string{"Alice drinks tea", "Alice drinks green tea", "Alice and Bob share a cat", "- 99", "+ p9 | person | nobody", "something else", "not a change", "+ p1 | hobby | Alice knits", `no class "hobby"`} {
		if !strings.Contains(fmt.Sprint(rec.Payload), want) {
			t.Errorf("record leaves out %q: %v", want, rec.Payload)
		}
	}
	h.chatter("Alice", "d", 20)
	h.remember()
	if b := h.book(chat1); len(b) != 1 {
		t.Fatalf("none changed the book: %+v", b)
	}
	if recs := h.memoryRecords(); recs[2].Outcome != "ok" {
		t.Errorf("none recorded as %s", recs[2].Outcome)
	}
	if added := fmt.Sprint(payloadOf(h.memoryRecords()[0])["added"]); !strings.Contains(added, "class:person half_life:90") {
		t.Errorf("an added entry's record leaves out its half-life: %s", added)
	}
}

// What the book shows around an entry, which a memory model copies into
// what it writes, is not kept in the entry: a class on a rewrite or merge,
// the date and class before the text, who it is about after it.
func TestMemoryAnswerLeavesOutWhatTheBookShows(t *testing.T) {
	for _, c := range []struct{ line, text string }{
		{"~ 10 | agent | Alice tested the stickers", "Alice tested the stickers"},
		{"~ 10 | Agent| Alice tested the stickers", "Alice tested the stickers"},
		{"= 10 11 | event | Alice and Bob met", "Alice and Bob met"},
		{"~ 8 | [2026-11-29, news] ANT fell below 83", "ANT fell below 83"},
		{"~ 16 | Bob may invite a bot (about: Alice (Al) ⟦group owner⟧ ⟦operator⟧, Bob)", "Bob may invite a bot"},
		{"+ p1 | event | Alice met Bob (about: Alice)", "Alice met Bob"},
		{"+ p1 | event | [2026-11-26, event] Alice met Bob", "Alice met Bob"},
		// Only a class is taken out, and only from before the text.
		{"~ 10 | hobby | knitting", "hobby | knitting"},
		{"~ 10 | Alice says event | news is her job", "Alice says event | news is her job"},
		{"~ 10 | Alice asked (about: the trip) and left", "Alice asked (about: the trip) and left"},
	} {
		ops, _, bad := parseMemory(c.line)
		if len(bad) > 0 || len(ops) != 1 || ops[0].text != c.text {
			t.Errorf("%q: %+v %v", c.line, ops, bad)
		}
	}
	// Nothing left once they are taken out is no change.
	for _, line := range []string{"~ 10 | agent |", "~ 10 | [2026-11-29, news]", "+ p1 | event | (about: Alice)"} {
		if ops, _, bad := parseMemory(line); len(ops) != 0 || len(bad) != 1 {
			t.Errorf("%q: %+v %v", line, ops, bad)
		}
	}
}

// A new entry written with the class where the tags go, or with people
// named there, is taken as about no one, or about those of the request the
// names stand for each alone; the names that do not are left out, and the
// record shows every line so read.
func TestMemoryTakesNewEntriesNotWrittenAsAsked(t *testing.T) {
	tg := newTagger()
	for _, p := range [][2]string{
		{"user:kobayashi", "小林"},
		{"user:owner", "主人 (美波里Arashi) " + ownerMark + " " + operatorMark},
		{"user:alex1", "Alex"},
		{"user:alex2", "Alex"},
		{"user:coffee", "咖啡"},
	} {
		tg.tag(p[0], p[1])
	}
	for _, c := range []struct {
		line    string
		class   string
		people  []string
		as      string
		dropped string
	}{
		// As answered on Eku's chats.
		{"+ group | 「别担心，我已经睡着了」在2026-11-30凌晨被美波里Arashi、森其的风火、榴莲玖茶喵复读", "group", nil, looseUntagged, ""},
		{"+ 小林 | event | 小林2026-11-30发业主群截图：930业主腿骨折仍跳绳，被830投诉", "event", []string{"user:kobayashi"}, looseNamed, ""},
		// A name with a space in it, as shown, without its marks, or either half.
		{"+ 主人 (美波里Arashi) ⟦group owner⟧ ⟦operator⟧ | person | 主人住在东京", "person", []string{"user:owner"}, looseNamed, ""},
		{"+ 主人 (美波里Arashi) | person | 主人住在东京", "person", []string{"user:owner"}, looseNamed, ""},
		{"+ 美波里Arashi | person | 主人住在东京", "person", []string{"user:owner"}, looseNamed, ""},
		{"+ 主人 小林 | event | 主人和小林约了周六", "event", []string{"user:kobayashi", "user:owner"}, looseNamed, ""},
		{"+ 小林、咖啡 | group | 小林叫咖啡师傅", "group", []string{"user:coffee", "user:kobayashi"}, looseNamed, ""},
		// Two of the request go by it: no one is guessed.
		{"+ Alex | event | Alex 搬家了", "event", nil, looseNamed, "[Alex]"},
		{"+ Alex 小林 | event | Alex 和小林吵架", "event", []string{"user:kobayashi"}, looseNamed, "[Alex]"},
		// Only in the memory, not in the request.
		{"+ Carol 小林 | event | Carol 和小林吵架", "event", []string{"user:kobayashi"}, looseNamed, "[Carol]"},
		// Tags and names together: each read as it is.
		{"+ p5 小林 | group | 小林叫咖啡师傅", "group", []string{"user:coffee", "user:kobayashi"}, looseNamed, ""},
		// Written as asked.
		{"+ | group | 群里周五一起打游戏", "group", nil, "", ""},
		{"+ p1 | event | 小林搬家了", "event", []string{"user:kobayashi"}, "", ""},
	} {
		ops, _, bad := parseMemory(c.line)
		if len(bad) > 0 || len(ops) != 1 {
			t.Errorf("%q: %+v %v", c.line, ops, bad)
			continue
		}
		_, r, book := applyMemory(nil, ops, tg, noteDay)
		if len(book) != 1 {
			t.Errorf("%q: %+v", c.line, r)
			continue
		}
		var people []string
		for id := range book[0].People {
			people = append(people, id)
		}
		slices.Sort(people)
		if book[0].Class != c.class || !slices.Equal(people, c.people) {
			t.Errorf("%q: class %s people %v, want %s %v", c.line, book[0].Class, people, c.class, c.people)
		}
		loose := fmt.Sprint(r.payload()["loose"])
		if c.as == "" {
			if loose != "<nil>" {
				t.Errorf("%q: recorded as loose: %s", c.line, loose)
			}
			continue
		}
		if !strings.Contains(loose, "as:"+c.as) || !strings.Contains(loose, "line:"+c.line) {
			t.Errorf("%q: loose %s", c.line, loose)
		}
		if dropped := fmt.Sprint(r.loose[0]["dropped"]); c.dropped != "" && dropped != c.dropped || c.dropped == "" && r.loose[0]["dropped"] != nil {
			t.Errorf("%q: dropped %s, want %s", c.line, dropped, c.dropped)
		}
	}
	// Read so only with no other |, and a tag not of the request still
	// leaves the line out.
	for line, why := range map[string]string{
		"+ event | 小林 | 小林搬家了":    `no class "小林"`,
		"+ p9 小林 | event | 小林搬家了": "",
	} {
		ops, _, bad := parseMemory(line)
		if why != "" {
			if len(ops) != 0 || !strings.Contains(fmt.Sprint(bad), why) {
				t.Errorf("%q: %+v %v", line, ops, bad)
			}
			continue
		}
		if _, r, _ := applyMemory(nil, ops, tg, noteDay); len(r.added) != 0 || len(r.missing) != 1 {
			t.Errorf("%q: %+v", line, r)
		}
	}
	if !strings.Contains(consolidateRules, "\n+ | group | ") {
		t.Error("the rules show no entry about the chat as a whole with its tags left empty")
	}
}

// A merge naming an entry twice is not taken, so no entry is read once
// merged away; a person tagged twice in a new entry is about them once.
func TestMemoryMergeNamesEachEntryOnce(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0,
		"+ p1 p1 | person | Alice drinks tea\n+ p1 | person | Alice likes green tea",
		"= 1 2 2 | Alice drinks green tea\n= 1 1 | Alice drinks tea")
	h.chatter("Alice", "a", 20)
	h.remember()
	before := h.book(chat1)
	if added := fmt.Sprint(payloadOf(h.memoryRecords()[0])["added"]); !strings.Contains(added, "people:[Alice] text:Alice drinks tea") {
		t.Errorf("record %s", added)
	}
	h.chatter("Alice", "b", 20)
	h.remember()
	if after := h.book(chat1); len(after) != 2 || !after[0].Created.Equal(before[0].Created) || after[0].Text != "Alice drinks tea" {
		t.Fatalf("book %+v", after)
	}
	if got := fmt.Sprint(payloadOf(h.memoryRecords()[1])["unrecognized"]); strings.Count(got, "an entry named twice") != 2 {
		t.Fatalf("unrecognized %s", got)
	}
}

// Someone whose name now differs from the one noted is told of in a batch's
// request, which names them as they are called now.
func TestMemoryRequestTellsOfNamesThatChanged(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0, "none")
	h.m.operators = func() []string { return []string{"telegram:user:Alice"} }
	if err := h.m.store.keepMemory(context.Background(), "otogi", chat1, []memoryChange{{entry: memoryEntry{Text: "Alice drinks tea", People: map[string]string{"user:Alice": "Alice " + operatorMark}, Class: "person", HalfLife: 90, Reviewed: noteDay, Created: noteDay, Updated: noteDay}}}, nil); err != nil {
		t.Fatal(err)
	}
	h.chatter("Alice", "a", 20, func(e *otogi.Event) { e.Actor.Name = "Alicia" })
	h.remember()
	if got := section(h.llm["mem"].requests[0], memoryNowHeader); !strings.Contains(got, "\nNames noted then that differ now: Alice is now Alicia "+operatorMark+".") {
		t.Fatalf("the book's section:\n%s", got)
	}
}

// A message whose sender the platform gives no ID, as an anonymous admin's,
// is shown with no tag: an entry can't be about them.
func TestMemoryTagsNoSenderWithoutID(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0, "none")
	h.chatter("Alice", "a", 19)
	h.mustHandle(h.message("Admins", "anonymous", func(e *otogi.Event) { e.Actor.ID = "" }))
	h.remember()
	batch := section(h.llm["mem"].requests[0], memoryBatchHeader)
	if !strings.Contains(batch, "Alice (p1): a1") || !strings.Contains(batch, ": anonymous") || strings.Contains(batch, "(p2)") {
		t.Fatalf("batch:\n%s", batch)
	}
}

func TestMemoryRetriesWhenTheRequestFails(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0, "+ p1 | person | Alice drinks tea")
	mem := h.llm["mem"]
	mem.errs = []error{
		&llm.HTTPError{Provider: "mem", Status: 503, Message: "busy", Kind: otogi.ErrUnavailable},
		&llm.HTTPError{Provider: "mem", Status: 400, Message: "no such model", Kind: otogi.ErrInvalid},
		&llm.HTTPError{Provider: "mem", Status: 503, Message: "busy", Kind: otogi.ErrUnavailable},
		&llm.HTTPError{Provider: "mem", Status: 503, Message: "busy", Kind: otogi.ErrUnavailable},
	}
	h.chatter("Alice", "line ", 20)
	for range 4 {
		h.remember()
	}
	if len(mem.requests) != 4 {
		t.Fatalf("a failed request did not end the run: %d requests", len(mem.requests))
	}
	h.remember()
	if !strings.Contains(section(mem.requests[4], memoryBatchHeader), "line 1\n") {
		t.Fatal("after failed requests, the batch was not the same")
	}
	if b := h.book(chat1); len(b) != 1 {
		t.Fatalf("book %+v", b)
	}
	recs := h.memoryRecords()
	if len(recs) != 5 || recs[0].Outcome != "error" || payloadOf(recs[0])["failure"] != "request" || !strings.Contains(fmt.Sprint(payloadOf(recs[1])["error"]), "no such model") {
		t.Fatalf("records %+v", recs)
	}
}

func TestMemorySkipsABatchAnsweredUnusablyThreeTimes(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0, "nonsense", "more nonsense", "", "+ p1 | person | Alice drinks tea")
	mem := h.llm["mem"]
	mem.responses[2] = llm.Response{Finish: llm.FinishBlocked, Reason: "SAFETY"}
	h.chatter("Alice", "line ", 40)
	h.remember()
	if len(mem.requests) != 1 {
		t.Fatalf("an unusable answer was asked again in the same run: %d requests", len(mem.requests))
	}
	h.remember()
	h.remember()
	for i, req := range mem.requests[:3] {
		if !strings.Contains(section(req, memoryBatchHeader), "line 1\n") {
			t.Fatalf("request %d is not the first batch", i)
		}
	}
	if len(mem.requests) != 4 || !strings.Contains(section(mem.requests[3], memoryBatchHeader), "line 21") {
		t.Fatalf("after three unusable answers the next batch was not taken: %d requests", len(mem.requests))
	}
	recs := h.memoryRecords()
	if recs[0].Outcome != "error" || payloadOf(recs[0])["failure"] != "unusable" || recs[2].Outcome != "degraded" || payloadOf(recs[2])["skipped"] != true || recs[3].Outcome != "ok" {
		t.Fatalf("records %+v", recs)
	}
	// What the model said, and how it finished, is kept.
	if p := payloadOf(recs[0]); p["answer"] != "nonsense" || p["finish"] != llm.FinishStop {
		t.Errorf("record %+v", p)
	}
	if p := payloadOf(recs[2]); p["finish"] != llm.FinishBlocked || p["reason"] != "SAFETY" {
		t.Errorf("record %+v", p)
	}
}

func TestMemoryKeepsTheBookAndItsMarkTogether(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0, "+ p1 | person | Alice drinks tea")
	h.chatter("Alice", "line ", 20)
	db := h.m.store.db
	for _, q := range []string{
		"CREATE TRIGGER no_mark_insert BEFORE INSERT ON memory_marks BEGIN SELECT RAISE(ABORT, 'no'); END",
		"CREATE TRIGGER no_mark_update BEFORE UPDATE ON memory_marks BEGIN SELECT RAISE(ABORT, 'no'); END",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.m.remember(context.Background(), nil); err == nil {
		t.Fatal("no error when the mark could not be kept")
	}
	if b := h.book(chat1); len(b) != 0 {
		t.Fatalf("the book changed without its mark: %+v", b)
	}
	for _, q := range []string{"DROP TRIGGER no_mark_insert", "DROP TRIGGER no_mark_update"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	h.remember()
	h.remember()
	if b := h.book(chat1); len(b) != 1 {
		t.Fatalf("book %+v", b)
	}
	if n := len(h.llm["mem"].requests); n != 2 {
		t.Fatalf("requests %d, want the batch twice", n)
	}
}

// The memory model is told the classes, and files each new entry under one.
func TestMemoryRequestNamesTheClasses(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0, "none")
	h.chatter("Alice", "line ", 20)
	h.remember()
	system := h.llm["mem"].requests[0].System
	for _, c := range memoryClasses {
		if !strings.Contains(system, "\n- "+c.name+": "+strings.ReplaceAll(c.about, "{agent}", "otogi")+"\n") {
			t.Errorf("the system prompt leaves out class %s:\n%s", c.name, system)
		}
	}
	if strings.Contains(system, "{") {
		t.Errorf("a placeholder is left:\n%s", system)
	}
}

// An entry fades by its class's half-life and is forgotten under a fifth;
// what is still clear is kept. The forget is a chat.memory record.
func TestMemoryForgetsWhatFaded(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0,
		"+ p1 | news | Alice says the rocket launched\n+ p1 | person | Alice lives in Osaka")
	h.chatter("Alice", "line ", 20)
	h.remember()
	if len(h.book(chat1)) != 2 {
		t.Fatalf("book %+v", h.book(chat1))
	}
	h.now = h.now.Add(4 * 24 * time.Hour) // news: a quarter left, over a fifth
	h.remember()
	if len(h.book(chat1)) != 2 {
		t.Fatalf("forgotten too soon: %+v", h.book(chat1))
	}
	h.now = h.now.Add(24 * time.Hour) // news: 0.18
	h.remember()
	b := h.book(chat1)
	if len(b) != 1 || b[0].Text != "Alice lives in Osaka" {
		t.Fatalf("book %+v", b)
	}
	recs := h.memoryRecords()
	rec := recs[len(recs)-1]
	gone, _ := payloadOf(rec)["deleted"].([]map[string]any)
	if payloadOf(rec)["action"] != "forget" || rec.Outcome != "ok" || len(gone) != 1 || gone[0]["text"] != "Alice says the rocket launched" || gone[0]["why"] != "faded" || gone[0]["clarity"] != 0.18 {
		t.Fatalf("record %+v", rec)
	}
}

// Brought up again, rewritten or merged by a batch, an entry is kept
// longer: its half-life grows the more it had faded.
func TestMemoryKeepsLongerWhatComesUpAgain(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0,
		"+ p1 | event | Alice is moving house\n+ p1 | event | Alice packs boxes\n+ p1 | person | Alice has a cat",
		"~ 1 | Alice moved house on 11-20",
		"= 2 3 | Alice has a cat, who hates the boxes")
	h.chatter("Alice", "a", 20)
	h.remember()
	h.now = h.now.Add(7 * 24 * time.Hour) // events at half, the 20 messages after aside
	h.chatter("Alice", "b", 20)
	h.remember()
	b := h.book(chat1)
	if b[0].Text != "Alice moved house on 11-20" || b[0].HalfLife < 17.4 || b[0].HalfLife > 17.6 || !b[0].Reviewed.Equal(h.now) {
		t.Fatalf("rewritten %+v", b[0])
	}
	h.chatter("Alice", "c", 20)
	h.remember()
	b = h.book(chat1)
	if len(b) != 2 || b[1].ID != 2 || b[1].Class != "person" || b[1].HalfLife <= 90 || !b[1].Reviewed.Equal(h.now) {
		t.Fatalf("merged %+v: it keeps the class of the entry that lasts longest, reviewed", b)
	}
	h.now = h.now.Add(13 * 24 * time.Hour) // an event left alone would be at 0.5^(20/7), gone; the rewritten one is at 0.5^(13/17.5)
	h.remember()
	if b := h.book(chat1); len(b) != 2 {
		t.Fatalf("an entry brought up again was forgotten: %+v", b)
	}
}

// A book over memoryMaxEntries loses those that would be forgotten soonest.
func TestMemoryKeepsAtMostItsLimit(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0, "none")
	var changes []memoryChange
	for i := range memoryMaxEntries + 2 {
		e := memoryEntry{Text: fmt.Sprintf("thing %d", i), People: map[string]string{}, Class: "person", HalfLife: 90, Reviewed: h.now, Created: h.now, Updated: h.now}
		if i < 2 {
			e.Class, e.HalfLife = "event", 7
		}
		changes = append(changes, memoryChange{entry: e})
	}
	if err := h.m.store.keepMemory(context.Background(), "otogi", chat1, changes, nil); err != nil {
		t.Fatal(err)
	}
	h.remember()
	b := h.book(chat1)
	if len(b) != memoryMaxEntries || b[0].Text != "thing 2" {
		t.Fatalf("%d entries, first %+v", len(b), b[0])
	}
	recs := h.memoryRecords()
	gone, _ := payloadOf(recs[len(recs)-1])["deleted"].([]map[string]any)
	if len(gone) != 2 || gone[0]["why"] != "over the limit" {
		t.Fatalf("record %+v", recs[len(recs)-1])
	}
}

func TestMemoryTakesAtMostThreeBatchesARunOldestFirst(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0, "none")
	h.host.lists[[2]string{"otogi", "telegram:chat:2"}] = "test"
	h.chatter("Alice", "two-", 40, inChat("chat:2"))
	h.chatter("Alice", "one-", 40)
	mem := h.llm["mem"]
	h.remember()
	if len(mem.requests) != 3 {
		t.Fatalf("requests %d, want 3", len(mem.requests))
	}
	for i, want := range []string{"two-1\n", "two-21", "one-1\n"} {
		if !strings.Contains(section(mem.requests[i], memoryBatchHeader), want) {
			t.Errorf("request %d is not the batch from %s", i, want)
		}
	}
	h.remember()
	if len(mem.requests) != 4 || !strings.Contains(section(mem.requests[3], memoryBatchHeader), "one-21") {
		t.Fatalf("the next run did not take the rest: %d requests", len(mem.requests))
	}
}

func TestMemoryConfig(t *testing.T) {
	t.Parallel()
	providers := func(name string) (llm.Provider, error) {
		if name == "gemini" || name == "cheap" {
			return &provider{}, nil
		}
		return nil, errors.New("not configured")
	}
	profile := func(mc MemoryConfig) []ProfileConfig {
		return []ProfileConfig{{Name: "a", Keywords: []string{"a"}, Provider: "gemini", Model: "m", Memory: &mc}}
	}
	m, err := New(Config{Profiles: profile(MemoryConfig{})}, providers, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := m.profiles[0].memory
	if got == nil || got.model != "m" || got.thinking != "minimal" || got.batch != 100 || got.provider == nil || got.recaller != got.memoryModel {
		t.Fatalf("defaults %+v", got)
	}
	if m, err := New(Config{Profiles: profile(MemoryConfig{Provider: "cheap", Model: "c", Thinking: "low", Batch: 50})}, providers, nil); err != nil || m.profiles[0].memory.model != "c" || m.profiles[0].memory.batch != 50 || m.profiles[0].memory.recaller.model != "c" || m.profiles[0].memory.recaller.thinking != "low" {
		t.Fatalf("set: %v", err)
	}
	m, err = New(Config{Profiles: profile(MemoryConfig{Thinking: "high", Recaller: &RecallerConfig{Provider: "cheap", Model: "r"}})}, providers, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.profiles[0].memory; got.model != "m" || got.thinking != "high" || got.recaller.model != "r" || got.recaller.thinking != "minimal" || got.recaller.provider == nil {
		t.Fatalf("with a recaller %+v", got)
	}
	for name, c := range map[string]struct {
		mc   MemoryConfig
		path string
	}{
		"small batch":           {MemoryConfig{Batch: 10}, "profiles[0].memory.batch"},
		"no such provider":      {MemoryConfig{Provider: "nope", Model: "x"}, "profiles[0].memory.provider"},
		"provider and no model": {MemoryConfig{Provider: "cheap"}, "profiles[0].memory.model"},
		"bad thinking":          {MemoryConfig{Thinking: "max"}, "profiles[0].memory.thinking"},
		"no such recaller":      {MemoryConfig{Recaller: &RecallerConfig{Provider: "nope", Model: "x"}}, "profiles[0].memory.recaller.provider"},
		"recaller and no model": {MemoryConfig{Recaller: &RecallerConfig{Provider: "cheap"}}, "profiles[0].memory.recaller.model"},
		"bad recaller thinking": {MemoryConfig{Recaller: &RecallerConfig{Provider: "cheap", Model: "x", Thinking: "max"}}, "profiles[0].memory.recaller.thinking"},
	} {
		_, err := New(Config{Profiles: profile(c.mc)}, providers, nil)
		var se *otogi.SettingError
		if !errors.As(err, &se) || se.Path != c.path {
			t.Errorf("%s: err %v, want a refusal at %s", name, err, c.path)
		}
	}
}

// A book whose request always fails, such as a batch the service refuses as
// too long, holds back no other: it is set aside for the run, takes none of
// its batches, and is asked again next run.
func TestMemoryAFailingBookHoldsBackNoOther(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0, "none")
	h.host.lists[[2]string{"otogi", "telegram:chat:2"}] = "test"
	mem := h.llm["mem"]
	mem.errFor = func(req llm.Request) error {
		if strings.Contains(section(req, memoryBatchHeader), "two-") {
			return &llm.HTTPError{Provider: "mem", Status: 400, Message: "too long", Kind: otogi.ErrInvalid}
		}
		return nil
	}
	h.chatter("Alice", "two-", 20, inChat("chat:2"))
	h.chatter("Alice", "one-", 80)
	h.remember()
	var one, two int
	for _, req := range mem.requests {
		if strings.Contains(section(req, memoryBatchHeader), "two-") {
			two++
		} else {
			one++
		}
	}
	if two != 1 || one != 3 {
		t.Fatalf("one run: %d requests for the failing book, %d for the other, want 1 and 3", two, one)
	}
	h.remember()
	if !strings.Contains(section(mem.requests[len(mem.requests)-1], memoryBatchHeader), "one-61") || !strings.Contains(section(mem.requests[len(mem.requests)-2], memoryBatchHeader), "two-1\n") {
		t.Fatal("the next run did not ask the failing book again and go on with the other")
	}
}
