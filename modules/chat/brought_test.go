package chat

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TundraWork/Ex-Otogi/pkg/decision"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// bringer is an agent that keeps a memory and is brought what bears on a
// reply, seeing the chat's last 10 messages, with no judge block and no
// tool to look things up with.
func bringer() ProfileConfig {
	p := rememberer()
	p.Context = ptr(10)
	p.Memory.Recall = &MemoryRecallConfig{}
	return p
}

// memoryScores answers the questions about memories with scores, by entry,
// and nothing else.
func memoryScores(scores map[int64]float64) func(string, decision.Request) (float64, bool) {
	return func(id string, _ decision.Request) (float64, bool) {
		for e, s := range scores {
			if id == memoryQuestionID(e) {
				return s, true
			}
		}
		return 0, strings.HasPrefix(id, "m")
	}
}

// The request before a reply asks about the memories of the people in the
// chat the agent sees and of the chat itself; those past the threshold, the
// surest 3, end the turn in that request alone, and are not reviewed.
func TestMemoryBrought(t *testing.T) {
	t.Parallel()
	d := &decider{answer: memoryScores(map[int64]float64{1: 0.95, 2: 0.2, 3: 0.85, 5: 0.9, 6: 0.81, 7: 0.5})}
	h := newJudged(t, d, bringer())
	if got := h.m.profiles[0].memory.recall; got != 0.8 {
		t.Fatalf("threshold %v", got)
	}
	h.noted(chat1, "Alice drinks tea", map[string]string{"user:Alice": "Alice"}, noteDay)
	h.noted(chat1, "Bob sails", map[string]string{"user:Bob": "Bob"}, noteDay)
	h.noted(chat1, "The group meets on Fridays", map[string]string{}, noteDay)
	h.noted(chat1, "Carol sings", map[string]string{"user:Carol": "Carol"}, noteDay)
	h.noted(chat1, "Alice knits", map[string]string{"user:Alice": "Alice"}, noteDay)
	h.noted(chat1, "Alice runs", map[string]string{"user:Alice": "Alice"}, noteDay)
	h.noted(chat1, "Alice swims", map[string]string{"user:Alice": "Alice"}, noteDay)
	h.mustHandle(h.message("Bob", "tea or coffee?"))
	h.mustHandle(h.message("Alice", "otogi what should I drink?"))
	if len(d.requests) != 1 {
		t.Fatalf("%d decision requests", len(d.requests))
	}
	req := d.requests[0]
	var asked []string
	for id := range req.Questions {
		asked = append(asked, id)
	}
	slices.Sort(asked)
	if want := []string{"m1", "m2", "m3", "m5", "m6", "m7"}; !slices.Equal(asked, want) {
		t.Fatalf("asked about %v, want %v", asked, want)
	}
	if q := req.Questions["m1"]; !strings.Contains(q.Instructions, "m1 in state.memories") || q.Criteria != nil {
		t.Errorf("question %+v", q)
	}
	if got := req.State.(briefState).Memories; len(got) != 6 || got["m1"] != "Alice drinks tea" || got["m3"] != "The group meets on Fridays" {
		t.Errorf("memories %v", got)
	}
	if got := req.State.(briefState).Renamed; got != "" {
		t.Errorf("renamed %q, with nobody renamed", got)
	}
	turn := lastUserText(h.llm["otogi"].requests[0])
	note := "(" + broughtHeader + "\n- [2026-10-20] Alice drinks tea\n- [2026-10-20] Alice knits\n- [2026-10-20] The group meets on Fridays)"
	if !strings.HasSuffix(turn, note) {
		t.Fatalf("turn %q, want it to end with\n%s", turn, note)
	}
	rec, ok := lastReply(h)["recall"].(*memoryBrief)
	if !ok || rec.Candidates != 6 || rec.Threshold != 0.8 || fmt.Sprint(rec.Brought) != "[{1 0.95} {5 0.9} {3 0.85}]" || rec.Error != "" {
		t.Fatalf("record %+v", lastReply(h)["recall"])
	}
	for _, e := range h.book(chat1) {
		if e.HalfLife != 90 || !e.Reviewed.Equal(noteDay) {
			t.Fatalf("a memory brought was reviewed: %+v", e)
		}
	}
	h.mustHandle(h.message("Alice", "and later?", replyingTo("agent-1")))
	if next := h.llm["otogi"].requests[1]; len(next.Turns) < 2 || strings.Contains(next.Turns[0].Content.PlainText(), broughtHeader) {
		t.Fatalf("the thread kept the memories brought: %+v", next.Turns)
	}
}

// A candidate about someone called otherwise now is asked about with the
// names that changed, as the chat the decision service reads names them now.
func TestMemoryBroughtTellsOfNamesThatChanged(t *testing.T) {
	t.Parallel()
	d := &decider{answer: memoryScores(nil)}
	h := newJudged(t, d, bringer())
	h.noted(chat1, "Alice drinks tea", map[string]string{"user:Alice": "Alice"}, noteDay)
	h.mustHandle(h.message("Alice", "otogi what should I drink?", func(e *otogi.Event) { e.Actor.Name = "Alicia" }))
	if got := d.requests[0].State.(briefState).Renamed; got != "Names noted then that differ now: Alice is now Alicia." {
		t.Fatalf("renamed %q", got)
	}
}

// Remembering something of the chat, none of it about the people present,
// nothing is asked, and the record says there were no candidates.
func TestMemoryNoCandidates(t *testing.T) {
	t.Parallel()
	d := &decider{answer: memoryScores(nil)}
	h := newJudged(t, d, bringer())
	h.noted(chat1, "Carol sings", map[string]string{"user:Carol": "Carol"}, noteDay)
	h.mustHandle(h.message("Alice", "otogi hi"))
	if len(d.requests) != 0 {
		t.Fatalf("%d decision requests", len(d.requests))
	}
	if rec, ok := lastReply(h)["recall"].(*memoryBrief); !ok || rec.Candidates != 0 || rec.Threshold != 0.8 || rec.Error != "" {
		t.Fatalf("record %+v", lastReply(h)["recall"])
	}
}

// With no candidates, a brief asked for the lookup alone that fails is no
// failure of the memories, which were not asked about.
func TestMemoryNoCandidatesLookupFails(t *testing.T) {
	t.Parallel()
	d := &decider{err: errors.New("decision: unavailable")}
	p := lookingProfile("otogi")
	p.Memory = &MemoryConfig{Recall: &MemoryRecallConfig{}}
	h := newJudged(t, d, p)
	h.noted(chat1, "Carol sings", map[string]string{"user:Carol": "Carol"}, noteDay)
	h.mustHandle(h.message("Alice", "otogi which tea is in season?"))
	if rec, ok := lastReply(h)["recall"].(*memoryBrief); !ok || rec.Candidates != 0 || rec.Error != "" {
		t.Fatalf("recall record %+v", lastReply(h)["recall"])
	}
	if rec, ok := lastReply(h)["lookup"].(*briefed); !ok || !strings.Contains(rec.Error, "unavailable") {
		t.Fatalf("lookup record %+v", lastReply(h)["lookup"])
	}
}

// With none past the threshold, nothing is brought, and the record says how
// many were asked about.
func TestMemoryNoneBrought(t *testing.T) {
	t.Parallel()
	d := &decider{answer: memoryScores(map[int64]float64{1: 0.79})}
	h := newJudged(t, d, bringer())
	h.noted(chat1, "Alice drinks tea", map[string]string{"user:Alice": "Alice"}, noteDay)
	h.mustHandle(h.message("Alice", "otogi hi"))
	if strings.Contains(lastUserText(h.llm["otogi"].requests[0]), broughtHeader) {
		t.Fatal("brought a memory under the threshold")
	}
	if rec, ok := lastReply(h)["recall"].(*memoryBrief); !ok || rec.Candidates != 1 || len(rec.Brought) != 0 {
		t.Fatalf("record %+v", lastReply(h)["recall"])
	}
}

// A failed request brings nothing: the agent answers, and the record says
// why.
func TestMemoryBroughtFailure(t *testing.T) {
	t.Parallel()
	d := &decider{err: errors.New("decision: unavailable")}
	h := newJudged(t, d, bringer())
	h.noted(chat1, "Alice drinks tea", map[string]string{"user:Alice": "Alice"}, noteDay)
	h.mustHandle(h.message("Alice", "otogi what should I drink?"))
	if n := h.llm["otogi"].count(); n != 1 {
		t.Fatalf("%d replies", n)
	}
	if strings.Contains(lastUserText(h.llm["otogi"].requests[0]), broughtHeader) {
		t.Error("brought a memory")
	}
	if rec, ok := lastReply(h)["recall"].(*memoryBrief); !ok || !strings.Contains(rec.Error, "unavailable") || len(rec.Brought) != 0 {
		t.Fatalf("record %+v", lastReply(h)["recall"])
	}
}

// With more than 60 candidates, those reviewed last are asked about; with
// no memory of the chat, or without recall, nothing is asked.
func TestMemoryCandidates(t *testing.T) {
	t.Parallel()
	d := &decider{answer: memoryScores(nil)}
	h := newJudged(t, d, bringer(), ProfileConfig{Name: "sol", Keywords: []string{"sol"}, Provider: "sol", Model: "m", Memory: &MemoryConfig{}})
	for i := range memoryCandidatesMost + 1 {
		h.noted(chat1, fmt.Sprintf("joke %d", i), map[string]string{}, noteDay.Add(time.Duration(i)*time.Minute))
	}
	h.mustHandle(h.message("Alice", "otogi hi"))
	req := d.requests[0]
	if _, ok := req.Questions["m1"]; ok || len(req.Questions) != memoryCandidatesMost {
		t.Fatalf("%d questions, the oldest among them: %v", len(req.Questions), ok)
	}
	h.host.lists[[2]string{"otogi", "telegram:chat:2"}] = "test"
	h.mustHandle(h.message("Alice", "otogi hi", inChat("chat:2")))
	h.host.lists[[2]string{"sol", "telegram:chat:1"}] = "test"
	h.mustHandle(h.message("Alice", "sol hi"))
	if len(d.requests) != 1 {
		t.Fatalf("asked %d times: with no memory of the chat, or no recall, nothing is asked", len(d.requests))
	}
	if _, ok := lastReply(h)["recall"]; ok {
		t.Error("the record says something was asked")
	}
}

// Brought memories and the lookup are asked in one request, and both notes
// end the turn: the memories, then the lookup.
func TestMemoryBroughtWithLookup(t *testing.T) {
	t.Parallel()
	d := &decider{answer: func(id string, req decision.Request) (float64, bool) {
		if id == lookupID {
			return 0.9, true
		}
		return memoryScores(map[int64]float64{1: 0.9})(id, req)
	}}
	p := lookingProfile("otogi")
	p.Memory = &MemoryConfig{Recall: &MemoryRecallConfig{Threshold: 0.6}}
	h := newJudged(t, d, p)
	h.noted(chat1, "Alice drinks tea", map[string]string{"user:Alice": "Alice"}, noteDay)
	h.mustHandle(h.message("Alice", "otogi which tea is in season?"))
	if len(d.requests) != 1 {
		t.Fatalf("%d decision requests", len(d.requests))
	}
	turn := lastUserText(h.llm["otogi"].requests[0])
	if i := strings.Index(turn, "- [2026-10-20] Alice drinks tea)"); i < 0 || !strings.HasSuffix(turn, lookupNote) || i > strings.Index(turn, lookupNote) {
		t.Fatalf("turn %q", turn)
	}
	if rec, ok := lastReply(h)["recall"].(*memoryBrief); !ok || rec.Threshold != 0.6 {
		t.Fatalf("record %+v", lastReply(h)["recall"])
	}
	if _, ok := lastReply(h)["lookup"].(*briefed); !ok {
		t.Fatal("no lookup record")
	}
}
