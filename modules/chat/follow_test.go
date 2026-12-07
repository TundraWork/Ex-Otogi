package chat

import (
	"errors"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/TundraWork/Ex-Otogi/pkg/decision"
	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// followProfile is an agent that keeps up its exchanges, and is woken by
// address too when wake is not zero.
func followProfile(name string, wake, follow float64) ProfileConfig {
	p := ProfileConfig{Name: name, Keywords: []string{name}, Provider: name, Model: "m", Judge: &JudgeConfig{Follow: &FollowConfig{Threshold: follow}}}
	if wake > 0 {
		p.Judge.Wake = &WakeConfig{Threshold: wake}
	}
	return p
}

// questionsOf names the questions of request i.
func questionsOf(d *decider, i int) []string {
	var out []string
	for id := range d.requests[i].Questions {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// An agent that spoke in the conversation is asked about each message that
// may carry on its exchange, from its point of view, and answers one that
// does, told why it speaks; one whose line is before a gap of over half an
// hour is not asked; an agent that has not spoken is not asked.
func TestFollowUp(t *testing.T) {
	d := &decider{follow: map[string]float64{"a1": 0.9}}
	h := newJudged(t, d, followProfile("luna", 0, 0.5))
	h.mustHandle(h.message("Alice", "anyone up?"))
	if len(d.requests) != 0 {
		t.Fatalf("asked %d times before luna spoke", len(d.requests))
	}
	h.replayAgent(t, "luna", "follow", "I am!", 1)
	h.mustHandle(h.message("Alice", "nice, what are you doing?"))
	if len(d.requests) != 1 || len(h.llm["luna"].requests) != 1 {
		t.Fatalf("decision requests %d, replies %d", len(d.requests), len(h.llm["luna"].requests))
	}
	if q := questionsOf(d, 0); !slices.Equal(q, []string{"follow.a1.m3"}) {
		t.Fatalf("questions %v", q)
	}
	q := d.requests[0].Questions["follow.a1.m3"]
	if !strings.Contains(q.Instructions, "You are agent a1") || !strings.Contains(q.Criteria.False, "A reaction that needs no reply") {
		t.Fatalf("question %+v", q)
	}
	state := d.requests[0].State.(judgeState)
	if state.History[1].From != "a1 luna" {
		t.Fatalf("state %+v", state)
	}
	if got := lastUserText(h.llm["luna"].requests[0]); !strings.HasSuffix(got, followNote) {
		t.Fatalf("the model was not told why it speaks: %q", got)
	}
	rec := lastReply(h)
	j := rec["judged"].(*judgment)
	// Alice's two messages one step apart, luna's turn a step back: luna
	// 2^(-1/50) = 0.986 against Alice's 1.986, a share of 0.497, just
	// under the 0.5 one person allows.
	if rec["trigger"] != "follow" || j.Score != 0.9 || j.Threshold != 0.5 || j.Share == nil ||
		!near(j.Share.Ratio, 0.49653432) || !near(j.Share.People, 1) || !near(j.Share.Allowed, 0.5) {
		t.Fatalf("record %+v, judged %+v", rec, j)
	}

	h.now = h.now.Add(31 * time.Minute)
	h.mustHandle(h.message("Alice", "morning, everyone"))
	if len(d.requests) != 1 {
		t.Fatal("asked about a message after a long gap")
	}
}

// The follow threshold rises once the agent's share passes what the people
// talking allow, counting its messages. Replies it was called for do not
// count. The numbers are computed apart, in a reference script.
func TestFollowShare(t *testing.T) {
	d := &decider{follow: map[string]float64{"a1": 0.1}} // nothing follows up yet
	h := newJudged(t, d, followProfile("luna", 0, 0.5))
	h.mustHandle(h.message("Alice", "a"))
	h.replayAgent(t, "luna", "follow", "1", 1)
	h.mustHandle(h.message("Bob", "b"))
	h.replayAgent(t, "luna", "follow", "2", 2)
	h.replayAgent(t, "luna", "mention", "called", 5)
	h.replayAgent(t, "luna", "follow", "3", 3)
	h.mustHandle(h.message("Bob", "bb"))
	h.replayAgent(t, "luna", "decision", "called again", 6)
	h.replayAgent(t, "luna", "follow", "4", 4)
	h.mustHandle(h.message("Carol", "[sticker]"))
	// luna 4 unasked messages, faded to 3.84 (the two it was called for do
	// not count); Alice, Bob, Bob and Carol, then Alice: 2.79 people, a
	// typical member of 1.77, a share of 2.17 past the 0.64 they allow,
	// and the threshold 0.5 + 0.3 × 1.53, capped at 0.9.
	d.follow["a1"] = 0.85
	held := h.message("Alice", "aa")
	h.mustHandle(held)
	if len(h.llm["luna"].requests) != 0 {
		t.Fatalf("replies %d", len(h.llm["luna"].requests))
	}
	// Held back by the share alone, so it is recorded.
	r := h.host.records[len(h.host.records)-1]
	p, _ := r.Payload.(map[string]any)
	s, _ := p["share"].(shareOf)
	if r.Kind != "chat.held" || r.Outcome != "skipped" || r.Event != held.ID || p["profile"] != "luna" || p["trigger"] != "follow" ||
		p["score"] != 0.85 || p["base"] != 0.5 || !near(p["threshold"].(float64), shareCap) ||
		!near(s.Ratio, 2.170401762) || !near(s.Allowed, 0.640072171) || !near(s.Messages, 3.837240833) || !near(s.Typical, 1.767986416) || !near(s.People, 2.786179496) {
		t.Fatalf("held record %s %s %+v", r.Kind, r.Outcome, r.Payload)
	}
	// Alice's third message: 2.57 people, the typical member up to 2.14,
	// the share down to 1.77 against 0.62, the threshold 0.844.
	h.mustHandle(h.message("Alice", "aaa"))
	j, _ := lastReply(h)["judged"].(*judgment)
	if j == nil || j.Share == nil || !near(j.Share.Ratio, 1.772497269) || !near(j.Share.Allowed, 0.624433678) || !near(j.Threshold, 0.844419077) {
		t.Fatalf("judged %+v", j)
	}
	// Its reply is a follow-up too: the next share counts it.
	if cause := turnCause(t, h, "agent-1"); cause != "follow" {
		t.Fatalf("the reply's turn says %q, want follow", cause)
	}
}

// Each message of a turn counts, as each of a member's does: luna's turn sent
// as two lines takes twice the share of TestFollowUp's one, 0.993, past the
// 0.5 one person allows, and the threshold 0.5 + 0.3 × 0.493.
func TestFollowShareCountsMessages(t *testing.T) {
	d := &decider{follow: map[string]float64{"a1": 0.9}}
	h := newJudged(t, d, followProfile("luna", 0, 0.5))
	h.mustHandle(h.message("Alice", "anyone up?"))
	var sent []sentMessage
	for _, source := range []string{"luna-1a", "luna-1b"} {
		h.mustHandle(h.message("bot", source, func(e *otogi.Event) { e.Direction, e.SourceID = otogi.DirectionOutgoing, otogi.SourceEventID(source) }))
		sent = append(sent, sentMessage{Ref: otogi.EventRef{Platform: "telegram", Account: "main", Conversation: "chat:1", SourceEvent: otogi.SourceEventID(source)}})
	}
	turn := []storedTurn{{Turn: llm.Turn{Role: llm.RoleUser, Content: otogi.TextMessage("(replayed)")}}}
	if _, err := h.m.store.thread(t.Context(), "luna", "follow", otogi.Destination{Platform: "telegram", Account: "main", Conversation: "chat:1"}, 0, turn, sent, h.now); err != nil {
		t.Fatal(err)
	}
	h.mustHandle(h.message("Alice", "nice, what are you doing?"))
	j, _ := lastReply(h)["judged"].(*judgment)
	if j == nil || j.Share == nil || !near(j.Share.Messages, 1.972465408) || !near(j.Share.Ratio, 0.99306864) || !near(j.Threshold, 0.647920592) {
		t.Fatalf("judged %+v", j)
	}
}

// What came before a long silence fades: at once, luna's four follow-ups
// with Bob take the threshold to the cap; four hours on, only a little of
// them is left; twelve hours on, the share is what it would be had they
// never been. Each judgment is past the cap, so it is answered.
func TestFollowShareFades(t *testing.T) {
	for _, c := range []struct {
		silence   time.Duration
		ratio     float64
		threshold float64
	}{
		{0, 2.461549636, shareCap},              // 2.00 people, allowed 0.58
		{4 * time.Hour, 0.5829023, 0.522807504}, // 1.08 people, allowed 0.51
		{12 * time.Hour, 0.496644123, 0.5},      // a chat of Alice and luna alone: 0.49653432
	} {
		t.Run(c.silence.String(), func(t *testing.T) {
			d := &decider{follow: map[string]float64{"a1": 0.1}} // nothing follows up yet
			h := newJudged(t, d, followProfile("luna", 0, 0.5))
			h.mustHandle(h.message("Bob", "b"))
			for i := range 4 {
				h.replayAgent(t, "luna", "follow", "earlier", i)
			}
			h.mustHandle(h.message("Bob", "bb"))
			h.now = h.now.Add(c.silence)
			h.mustHandle(h.message("Alice", "a"))
			h.replayAgent(t, "luna", "follow", "now", 4)
			d.follow["a1"] = 0.95
			h.mustHandle(h.message("Alice", "aa"))
			j, _ := lastReply(h)["judged"].(*judgment)
			if j == nil || j.Share == nil || !near(j.Share.Ratio, c.ratio) || !near(j.Threshold, c.threshold) {
				t.Fatalf("judged %+v", j)
			}
		})
	}
}

// A batch in which someone called the agent is no follow-up, though it
// opened with one: it takes the trigger and judgment of the message that
// called it, its turn is kept as called for, so the share leaves it out,
// and the agent is not told that nobody named it.
func TestABatchWithACallIsNoFollowUp(t *testing.T) {
	d := &decider{answer: func(id string, req decision.Request) (float64, bool) {
		text := asked(id, req)
		switch {
		case strings.HasPrefix(id, "done."):
			if text == "and then" {
				return 0.05, true // not finished: the batch waits
			}
			return 0.95, true
		case strings.HasPrefix(id, "wake."):
			if strings.HasPrefix(text, "luna,") {
				return 0.9, true
			}
			return 0.1, true
		case strings.HasPrefix(id, "follow."):
			return 0.9, true
		}
		return 0, false
	}}
	p := followProfile("luna", 0.7, 0.5)
	p.Judge.Wait = &WaitConfig{Min: otogi.Duration(50 * time.Millisecond), Max: otogi.Duration(3 * time.Second)}
	h := newJudged(t, d, p)
	h.replayAgent(t, "luna", "follow", "the train was late", 1)
	followUp := h.message("Alice", "and then")
	errc := make(chan error, 1)
	go func() { errc <- h.handle(followUp) }()
	eventually(t, "the follow-up to open a batch", func() bool {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		for _, w := range h.m.waits {
			if w.open != nil {
				return true
			}
		}
		return false
	})
	h.mustHandle(h.message("Bob", "luna, were you on it too?"))
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	if n := h.llm["luna"].count(); n != 1 {
		t.Fatalf("%d replies, want 1", n)
	}
	rec := lastReply(h)
	if b := batchOf(t, rec); !slices.Equal(b["messages"].([]string), []string{"m2", "m3"}) || rec["trigger"] != "decision" || rec["judged"].(*judgment).Score != 0.9 {
		t.Fatalf("record %+v", rec)
	}
	if got := lastUserText(h.llm["luna"].requests[0]); strings.Contains(got, followNote) {
		t.Fatalf("a batch with a call was told nobody named the agent: %q", got)
	}
	if cause := turnCause(t, h, "agent-1"); cause != "decision" {
		t.Fatalf("the reply's turn says %q, want decision", cause)
	}
}

// turnCause is what made the agent answer with the message it sent as source.
func turnCause(t *testing.T, h *harness, source string) string {
	t.Helper()
	_, _, cause, found, err := h.m.store.agentTurn(t.Context(), otogi.EventRef{Platform: "telegram", Account: "main", Conversation: "chat:1", SourceEvent: otogi.SourceEventID(source)})
	if err != nil || !found {
		t.Fatalf("turn of %s: found %v, %v", source, found, err)
	}
	return cause
}

func TestFollowThreshold(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ base, ratio, allowed, step, want float64 }{
		{0.5, 0, 0.8, 0.1, 0.5},
		{0.5, 1.3, 1.3, 0.1, 0.5},
		{0.5, 2.3, 1.3, 0.1, 0.6},
		{0.5, 2.3, 1.3, 0.3, 0.8},
		{0.5, 9, 1.3, 0.1, 0.9},
		{0.95, 9, 1.3, 0.1, 0.95}, // a base above the cap stays
	} {
		if got := (shareOf{Ratio: c.ratio, Allowed: c.allowed}).threshold(c.base, c.step); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("threshold(%v, step %v) of share %v allowed %v = %v, want %v", c.base, c.step, c.ratio, c.allowed, got, c.want)
		}
	}
}

// A message addressed to the agent wakes it as addressed, though it also
// carries on the exchange; when the request fails, only a name starting the
// message triggers it, as a keyword.
func TestWakeBeatsFollow(t *testing.T) {
	d := &decider{scores: map[string]float64{"a1": 0.8}, follow: map[string]float64{"a1": 0.95}}
	h := newJudged(t, d, followProfile("luna", 0.7, 0.5))
	h.replayAgent(t, "luna", "follow", "hi", 1)
	h.mustHandle(h.message("Alice", "and you, luna?"))
	if q := questionsOf(d, 0); !slices.Equal(q, []string{"follow.a1.m2", "wake.a1.m2"}) {
		t.Fatalf("questions %v", q)
	}
	if rec := lastReply(h); rec["trigger"] != "decision" || rec["judged"].(*judgment).Score != 0.8 {
		t.Fatalf("record %+v", rec)
	}
	if cause := turnCause(t, h, "agent-1"); cause != "decision" {
		t.Fatalf("the reply's turn says %q, want decision", cause)
	}

	d.err = errors.New("unavailable")
	h.mustHandle(h.message("Alice", "so what now"))
	if len(h.llm["luna"].requests) != 1 {
		t.Fatal("a failed request answered a follow-up")
	}
	h.mustHandle(h.message("Alice", "luna, so what now"))
	if len(h.llm["luna"].requests) != 2 || lastReply(h)["trigger"] != "keyword" {
		t.Fatalf("a failed request: replies %d, %+v", len(h.llm["luna"].requests), lastReply(h))
	}
}

// An agent that only follows up keeps its keyword as a trigger, and needs
// the decision service; an unset threshold is the form's default.
func TestFollowOnly(t *testing.T) {
	d := &decider{}
	h := newJudged(t, d, ProfileConfig{Name: "luna", Keywords: []string{"luna"}, Provider: "luna", Model: "m", Judge: &JudgeConfig{Follow: &FollowConfig{}}})
	h.mustHandle(h.message("Alice", "luna, hello"))
	if len(d.requests) != 0 || len(h.llm["luna"].requests) != 1 || lastReply(h)["trigger"] != "keyword" {
		t.Fatalf("decision requests %d, replies %d", len(d.requests), len(h.llm["luna"].requests))
	}
	if !slices.Contains(h.m.Descriptor().Requires, decision.Service) || h.m.profiles[0].follow != defaultFollow {
		t.Fatalf("requires %v, threshold %v", h.m.Descriptor().Requires, h.m.profiles[0].follow)
	}
	field, _ := reflect.TypeFor[FollowConfig]().FieldByName("Threshold")
	if tag := field.Tag.Get("default"); tag != strconv.FormatFloat(defaultFollow, 'g', -1, 64) {
		t.Fatalf("the form shows %s, an unset threshold is %v", tag, defaultFollow)
	}
}

// A sender's factor multiplies the follow threshold as it does the wake one;
// one that takes it past 1 leaves their messages unjudged, and says so.
func TestFollowThresholdFactor(t *testing.T) {
	d := &decider{follow: map[string]float64{"a1": 0.5}}
	h := newJudged(t, d, followProfile("luna", 0, 0.6))
	h.know(PersonConfig{User: "telegram:user:Owner", ThresholdFactor: 0.8}, PersonConfig{User: "telegram:user:Joker", ThresholdFactor: 2})
	h.mustHandle(h.message("Owner", "anyone around?")) // so that luna's one turn leaves its share under what one person allows
	h.replayAgent(t, "luna", "follow", "hi", 1)
	h.mustHandle(h.message("Owner", "and then?"))
	j, _ := lastReply(h)["judged"].(*judgment)
	if j == nil || math.Abs(j.Threshold-0.48) > 1e-9 || j.Factor != 0.8 {
		t.Fatalf("judged %+v", j)
	}
	asked := len(d.requests)
	joker := h.message("Joker", "and then?")
	h.mustHandle(joker)
	r := h.host.records[len(h.host.records)-1]
	if len(d.requests) != asked || r.Kind != "chat.unjudged" || r.Event != joker.ID || math.Abs(r.Payload.(map[string]any)["threshold"].(float64)-1.2) > 1e-9 {
		t.Fatalf("asked %d more; last record %s %+v", len(d.requests)-asked, r.Kind, r.Payload)
	}
}

// With judge.wait, a follow-up waits for its sender as a message to the agent
// does, but someone who sends runs of lines is waited for at least two of
// their rhythms, however finished each line seems; a message to the agent is
// answered once its sender has finished.
func TestFollowUpWaitsForSomeoneWhoSendsRuns(t *testing.T) {
	d := &decider{scores: map[string]float64{"a1": 0.1}, follow: map[string]float64{"a1": 0.9}, answer: finished()}
	p := followProfile("luna", 0.7, 0.5)
	p.Judge.Wait = &WaitConfig{Min: otogi.Duration(50 * time.Millisecond), Max: otogi.Duration(time.Second)}
	h := newJudged(t, d, p)
	first := h.message("Alice", "so I went to the station")
	h.mustHandle(first)
	h.mustHandle(h.message("Alice", "and the train was gone", func(e *otogi.Event) { e.OccurredAt = first.OccurredAt.Add(2 * time.Second) }))
	h.replayAgent(t, "luna", "follow", "oh no", 1)

	// Two of Alice's 3s rhythms is 6s: the wait ends at max.
	start := time.Now()
	h.mustHandle(h.message("Alice", "I had to walk home"))
	if took := time.Since(start); took < 900*time.Millisecond || lastReply(h)["trigger"] != "follow" {
		t.Fatalf("a follow-up answered after %v, %+v", took, lastReply(h))
	}
	// Two minutes on, after luna's answer: no run with the line before.
	d.scores["a1"] = 0.9
	h.now = h.now.Add(time.Minute)
	start = time.Now()
	h.mustHandle(h.message("Alice", "luna, do you walk much?"))
	if took := time.Since(start); took > 700*time.Millisecond || lastReply(h)["trigger"] != "decision" {
		t.Fatalf("a message to the agent answered after %v, %+v", took, lastReply(h))
	}
}
