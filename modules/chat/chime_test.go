package chat

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TundraWork/Ex-Otogi/pkg/decision"
	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// chimeProfile is an agent that speaks up unasked, waiting 20ms to 400ms for
// senders to finish; with wake, messages addressed to it are judged too.
func chimeProfile(name string, wake float64) ProfileConfig {
	p := waitingProfile(name, 20*time.Millisecond, 400*time.Millisecond)
	p.Judge.Chime = &ChimeConfig{}
	if wake > 0 {
		p.Judge.Wake = &WakeConfig{Threshold: wake}
	}
	return p
}

// newChiming starts agents with a timeout of a second: a wait to speak up
// lasts half of it at most, which it reaches, as rhythms are at least 3s.
func newChiming(t *testing.T, d *decider, profiles ...ProfileConfig) *harness {
	t.Helper()
	return newHarnessConfig(t, map[string]any{decision.Service: d}, Config{Profiles: profiles, Timeout: otogi.Duration(time.Second)})
}

// chiming answers chime questions with chime and still questions with
// still, and has every sender finished.
func chiming(chime, still float64) func(string, decision.Request) (float64, bool) {
	return func(id string, req decision.Request) (float64, bool) {
		switch {
		case strings.HasPrefix(id, "chime."):
			return chime, true
		case strings.HasPrefix(id, "still."):
			return still, true
		}
		return finished()(id, req)
	}
}

// levels is how many levels the question of req whose ID starts with prefix
// is scored on, 0 for a yes/no question.
func levels(t *testing.T, req decision.Request, prefix string) int {
	t.Helper()
	for id, q := range req.Questions {
		if strings.HasPrefix(id, prefix) {
			return len(q.Levels)
		}
	}
	t.Fatalf("no question %s* in %+v", prefix, req.Questions)
	return 0
}

// asks reports whether req has a question whose ID starts with prefix.
func asks(req decision.Request, prefix string) bool {
	for id := range req.Questions {
		if strings.HasPrefix(id, prefix) {
			return true
		}
	}
	return false
}

// waitingToChime reports whether the harness's first agent waits to speak up
// in the group.
func waitingToChime(h *harness) bool {
	_, waiting, _ := h.m.chimeOf(h.m.profiles[0], group)
	return waiting
}

// judge.chime waits for the chat to pause, so it needs judge.wait.
func TestChimeNeedsWait(t *testing.T) {
	t.Parallel()
	p := ProfileConfig{Name: "luna", Keywords: []string{"luna"}, Provider: "luna", Model: "m", Judge: &JudgeConfig{Chime: &ChimeConfig{}}}
	_, err := New(Config{Profiles: []ProfileConfig{p}}, func(string) (llm.Provider, error) { return &provider{}, nil }, nil)
	var se *otogi.SettingError
	if !errors.As(err, &se) || se.Path != "profiles[0].judge.chime" {
		t.Fatalf("err %v, want a refusal at profiles[0].judge.chime", err)
	}
	p = chimeProfile("luna", 0)
	if _, err := New(Config{Profiles: []ProfileConfig{p}}, func(string) (llm.Provider, error) { return &provider{}, nil }, nil); err != nil {
		t.Fatalf("with judge.wait: %v", err)
	}
}

// An agent is asked how much a message gives it to chime in on, a score of
// four levels, only while it is out of the conversation.
func TestChimeAskedOnlyOutOfTheConversation(t *testing.T) {
	t.Parallel()
	d := &decider{answer: chiming(0.1, 0)}
	h := newChiming(t, d, chimeProfile("luna", 0))
	h.mustHandle(h.message("Alice", "anyone tried the new Unity?"))
	if len(d.requests) != 1 || !asks(d.requests[0], "chime.a1.") {
		t.Fatalf("requests %+v", d.requests)
	}
	if n := levels(t, d.requests[0], "chime.a1."); n != 4 {
		t.Fatalf("the chime question has %d levels, want 4", n)
	}
	h.replayAgent(t, "luna", "decision", "I did", 1)
	h.mustHandle(h.message("Bob", "how was it"))
	if len(d.requests) != 1 {
		t.Fatalf("asked to chime in while in the conversation: %+v", d.requests[1].Questions)
	}
}

// Past the threshold, the agent waits for the chat to pause, at most half
// of timeout here, and speaks up told why.
func TestChimeWaitsForAPause(t *testing.T) {
	t.Parallel()
	h := newChiming(t, &decider{answer: chiming(0.9, 0)}, chimeProfile("luna", 0))
	start := time.Now()
	h.mustHandle(h.message("Alice", "anyone tried the new Unity?"))
	if took := time.Since(start); took < 450*time.Millisecond || took > time.Second {
		t.Fatalf("spoke up after %v, want the half second timeout allows", took)
	}
	reqs := h.llm["luna"].requests
	if len(reqs) != 1 || !strings.HasSuffix(lastUserText(reqs[0]), chimeNote) {
		t.Fatalf("requests %d, last text %q", len(reqs), lastUserText(reqs[0]))
	}
	rec := lastReply(h)
	j, _ := rec["judged"].(*judgment)
	if rec["trigger"] != "chime" || j == nil || j.Score != 0.9 || j.Threshold != 0.75 || !slices.Equal(batchOf(t, rec)["messages"].([]string), []string{"m1"}) {
		t.Fatalf("record %+v, judged %+v", rec, j)
	}
	if cause := turnCause(t, h, "agent-1"); cause != "chime" {
		t.Fatalf("the reply's turn says %q, want chime", cause)
	}
}

// A message that comes during the wait scores, on three levels, how much is
// still there for the agent to add: below judge.chime.still (0.4 unset), it
// gives up; at or above, it speaks up.
func TestChimeStill(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		setting, still float64
		spoke          bool
	}{{0, 0.3, false}, {0, 0.8, true}, {0, 0.4, true}, {0.5, 0.45, false}, {0.5, 0.6, true}} {
		d := &decider{answer: chiming(0.9, c.still)}
		pc := chimeProfile("luna", 0)
		pc.Judge.Chime.Still = c.setting
		h := newChiming(t, d, pc)
		first := h.message("Alice", "anyone tried the new Unity?")
		errc := make(chan error, 1)
		go func() { errc <- h.handle(first) }()
		eventually(t, "the wait to start", func() bool { return waitingToChime(h) })
		h.mustHandle(h.message("Bob", "anyway, dinner?"))
		if err := <-errc; err != nil {
			t.Fatal(err)
		}
		req := d.requests[len(d.requests)-1]
		if !asks(req, "still.a1") || asks(req, "chime.") {
			t.Fatalf("still %v of %v: the second message asked %+v", c.still, c.setting, req.Questions)
		}
		if n := levels(t, req, "still.a1"); n != 3 {
			t.Fatalf("the still question has %d levels, want 3", n)
		}
		if n := h.llm["luna"].count(); (n == 1) != c.spoke {
			t.Fatalf("still %v of %v: %d replies", c.still, c.setting, n)
		}
		r := h.host.records[len(h.host.records)-1]
		p, _ := r.Payload.(map[string]any)
		if c.spoke {
			if r.Kind != "chat.reply" || r.Outcome != "ok" || p["trigger"] != "chime" {
				t.Fatalf("still %v of %v: record %s %s %+v", c.still, c.setting, r.Kind, r.Outcome, p)
			}
			continue
		}
		if r.Kind != "chat.reply" || r.Outcome != "skipped" || p["skipped"] != "still" || batchOf(t, p)["still"] != c.still {
			t.Fatalf("still %v of %v: record %s %s %+v", c.still, c.setting, r.Kind, r.Outcome, p)
		}
		if waitingToChime(h) {
			t.Fatalf("still %v of %v: still waiting after giving up", c.still, c.setting)
		}
	}
}

// Called during the wait, the agent answers both messages as called, once
// the caller has finished, without the chime's note.
func TestChimeCalledDuringTheWait(t *testing.T) {
	t.Parallel()
	d := &decider{answer: func(id string, req decision.Request) (float64, bool) {
		if strings.HasPrefix(id, "to.a") {
			if strings.Contains(asked(id, req), "what do you think") {
				return 0.9, true
			}
			return 0.1, true
		}
		return chiming(0.9, 0.8)(id, req)
	}}
	// wait.max of 100ms: called, the agent answers well before the half
	// second the chime would wait.
	p := chimeProfile("luna", 0.7)
	p.Judge.Wait.Max = otogi.Duration(100 * time.Millisecond)
	h := newChiming(t, d, p)
	start := time.Now()
	first := h.message("Alice", "anyone tried the new Unity?")
	errc := make(chan error, 1)
	go func() { errc <- h.handle(first) }()
	eventually(t, "the wait to start", func() bool { return waitingToChime(h) })
	h.mustHandle(h.message("Bob", "luna what do you think"))
	if waitingToChime(h) {
		t.Fatal("still waiting to speak up after the call: a message that moves on would drop the batch")
	}
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 350*time.Millisecond {
		t.Fatalf("answered after %v: the call should end the wait for a pause", took)
	}
	reqs := h.llm["luna"].requests
	if len(reqs) != 1 || strings.Contains(lastUserText(reqs[0]), chimeNote) {
		t.Fatalf("requests %d, last text %q", len(reqs), lastUserText(reqs[0]))
	}
	rec := lastReply(h)
	if rec["trigger"] != "decision" || !slices.Equal(batchOf(t, rec)["messages"].([]string), []string{"m1", "m2"}) {
		t.Fatalf("record %+v", rec)
	}
	if cause := turnCause(t, h, "agent-1"); cause != "decision" {
		t.Fatalf("the reply's turn says %q, want decision", cause)
	}
}

// The pause is 3.8 rhythms just past the threshold and 2 at a score of 1,
// by how far past the threshold the score is: at 0.55, Eku's
// 2·(1+2·(1-score)). At a threshold of 1, a score of 1 waits 2.
func TestChimeHold(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		score, threshold float64
		r                time.Duration
		want             time.Duration
	}{
		{1, 0.75, 3 * time.Second, 6 * time.Second},
		{0.75, 0.75, 10 * time.Second, 38 * time.Second},
		{0.875, 0.75, time.Second, 2900 * time.Millisecond},
		{0.55, 0.55, time.Second, 3800 * time.Millisecond},
		{0.775, 0.55, time.Second, 2900 * time.Millisecond},
		{0.9, 0.55, time.Second, 2400 * time.Millisecond},
		{0.5, 0.75, time.Second, 3800 * time.Millisecond},
		{1.2, 0.75, time.Second, 2 * time.Second},
		{1, 1, time.Second, 2 * time.Second},
	} {
		if got := chimeHold(c.score, c.threshold, c.r); math.Abs(float64(got-c.want)) > float64(time.Microsecond) {
			t.Errorf("chimeHold(%v, %v, %v) = %v, want %v", c.score, c.threshold, c.r, got, c.want)
		}
	}
}

// The pause goes by the threshold the chime passed, raised by the share,
// not by the agent's own: from the chime's message, and again from each
// message scored while the agent waits.
func TestChimeHoldByThePassedThreshold(t *testing.T) {
	t.Parallel()
	h := newChiming(t, &decider{}, chimeProfile("luna", 0))
	p := h.m.profiles[0]
	now := time.Now()
	b := h.m.enter(p, entry{e: h.message("Alice", "anyone tried the new Unity?"), at: now, trigger: "chime", j: &judgment{Score: 0.9, Threshold: 0.85}}, 1, true, 100*time.Millisecond, false)
	if b == nil {
		t.Fatal("the chime opened no batch")
	}
	deadline := func() time.Time {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return b.deadline
	}
	if want := now.Add(chimeHold(0.9, 0.85, 100*time.Millisecond)); !deadline().Equal(want) {
		t.Fatalf("deadline %v after the message, want %v", deadline().Sub(now), want.Sub(now))
	}
	later := now.Add(50 * time.Millisecond)
	h.m.heard(p, group, later, stillAnswer{score: 0.8, known: true}, 100*time.Millisecond)
	if want := later.Add(chimeHold(0.9, 0.85, 100*time.Millisecond)); !deadline().Equal(want) {
		t.Fatalf("after another message, deadline %v after the chime's, want %v", deadline().Sub(now), want.Sub(now))
	}
}

// The last message's score decides when the agent is due: a low one along
// the way does not end the wait, and a low last one does. A failed judgment
// after a low score leaves it: the agent gives up all the same.
func TestChimeLastStillDecides(t *testing.T) {
	t.Parallel()
	const failed = -1
	for _, c := range []struct {
		first, last float64
		spoke       bool
	}{{0.1, 0.8, true}, {0.8, 0.1, false}, {0.1, failed, false}} {
		asked := 0
		d := &decider{answer: func(id string, req decision.Request) (float64, bool) {
			if strings.HasPrefix(id, "still.") {
				asked++
				if asked == 1 {
					return c.first, true
				}
				return c.last, c.last != failed
			}
			return chiming(0.9, 0)(id, req)
		}}
		h := newChiming(t, d, chimeProfile("luna", 0))
		first := h.message("Alice", "anyone tried the new Unity?")
		errc := make(chan error, 1)
		go func() { errc <- h.handle(first) }()
		eventually(t, "the wait to start", func() bool { return waitingToChime(h) })
		h.mustHandle(h.message("Bob", "anyway, dinner?"))
		if !waitingToChime(h) {
			t.Fatalf("%v then %v: the wait ended at the first score", c.first, c.last)
		}
		h.mustHandle(h.message("Carol", "pasta again"))
		if err := <-errc; err != nil {
			t.Fatal(err)
		}
		if n := h.llm["luna"].count(); (n == 1) != c.spoke {
			t.Fatalf("%v then %v: %d replies", c.first, c.last, n)
		}
		want := c.last
		if c.last == failed {
			want = c.first
		}
		if p := lastReply(h); !c.spoke && (p["skipped"] != "still" || batchOf(t, p)["still"] != want) {
			t.Fatalf("%v then %v: record %+v", c.first, c.last, p)
		}
	}
}

// A message scored while the agent waits to speak up moves the pause to
// after it, by its sender's rhythm and the threshold the chime passed (here
// raised above the agent's 0.75), up to the longest wait, whatever its
// score, and its score replaces the last; a failed judgment changes nothing;
// the agent gives up once the message it meant to add to has left the
// recent chat.
func TestHeardMovesThePause(t *testing.T) {
	t.Parallel()
	h := newChiming(t, &decider{}, chimeProfile("luna", 0))
	p := h.m.profiles[0]
	t0 := time.Now()
	b := &batch{key: p.Name + "\x00" + group, p: p, entries: []entry{{e: h.message("Alice", "x"), at: t0}}, first: t0, deadline: t0.Add(time.Second),
		changed: make(chan struct{}, 1), chime: true, score: 0.9, bar: 0.85, latest: t0.Add(time.Minute)}
	h.m.mu.Lock()
	h.m.waits[b.key] = &waiting{open: b}
	h.m.mu.Unlock()
	deadline := func() time.Time {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return b.deadline
	}
	still := func() (float64, bool) {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		if b.gaveUp {
			t.Fatal("gave up before it was due")
		}
		if b.still == nil {
			return 0, false
		}
		return *b.still, true
	}
	h.m.heard(p, group, t0.Add(5*time.Second), stillAnswer{score: 0.8, known: true}, 2*time.Second)
	if want := t0.Add(5*time.Second + chimeHold(0.9, 0.85, 2*time.Second)); !deadline().Equal(want) {
		t.Fatalf("deadline %v after t0, want %v", deadline().Sub(t0), want.Sub(t0))
	}
	if s, ok := still(); !ok || s != 0.8 {
		t.Fatalf("still %v, %v, want 0.8", s, ok)
	}
	h.m.heard(p, group, t0.Add(7*time.Second), stillAnswer{score: 0.1, known: true}, 2*time.Second)
	if want := t0.Add(7*time.Second + chimeHold(0.9, 0.85, 2*time.Second)); !deadline().Equal(want) {
		t.Fatalf("after a low score, deadline %v after t0, want %v", deadline().Sub(t0), want.Sub(t0))
	}
	if s, ok := still(); !ok || s != 0.1 {
		t.Fatalf("still %v, %v, want 0.1", s, ok)
	}
	before := deadline()
	h.m.heard(p, group, t0.Add(9*time.Second), stillAnswer{}, time.Second)
	if !deadline().Equal(before) {
		t.Fatal("a failed judgment moved the pause")
	}
	if s, ok := still(); !ok || s != 0.1 {
		t.Fatalf("after a failed judgment, still %v, %v, want 0.1", s, ok)
	}
	h.m.heard(p, group, t0.Add(59*time.Second), stillAnswer{score: 0.8, known: true}, 10*time.Second)
	if !deadline().Equal(b.latest) {
		t.Fatalf("deadline %v after t0, want the longest wait", deadline().Sub(t0))
	}
	h.m.heard(p, group, t0.Add(60*time.Second), stillAnswer{gone: true}, time.Second)
	h.m.mu.Lock()
	gaveUp, last := b.gaveUp, b.still
	h.m.mu.Unlock()
	if !gaveUp || last != nil {
		t.Fatalf("gave up %v, still %v: want given up with no score, the message gone from the recent chat", gaveUp, last)
	}
	// Its record has no still: it gave up for the message gone, not for a
	// score.
	if err := h.m.giveUp(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	if rec := lastReply(h); rec["skipped"] != "still" || batchOf(t, rec)["still"] != nil {
		t.Fatalf("record %+v", rec)
	}
}

// Six messages after the one the agent means to add to (judge.chime.within,
// unset), it speaks without waiting for a pause, as a busy chat does not
// pause; a failed judgment counts all the same.
func TestHeardSpeaksWithin(t *testing.T) {
	t.Parallel()
	h := newChiming(t, &decider{}, chimeProfile("luna", 0))
	p := h.m.profiles[0]
	if p.chimeWithin != defaultChimeWithin {
		t.Fatalf("within %d, want %d", p.chimeWithin, defaultChimeWithin)
	}
	t0 := time.Now()
	b := &batch{key: p.Name + "\x00" + group, p: p, entries: []entry{{e: h.message("Alice", "x"), at: t0}}, first: t0, deadline: t0.Add(time.Second),
		changed: make(chan struct{}, 1), chime: true, score: 0.9, bar: 0.75, latest: t0.Add(time.Minute)}
	h.m.mu.Lock()
	h.m.waits[b.key] = &waiting{open: b}
	h.m.mu.Unlock()
	deadline := func() time.Time {
		h.m.mu.Lock()
		defer h.m.mu.Unlock()
		return b.deadline
	}
	for i := 1; i < defaultChimeWithin; i++ {
		at := t0.Add(time.Duration(i) * time.Second)
		h.m.heard(p, group, at, stillAnswer{score: 0.8, known: true}, 10*time.Second)
		if want := at.Add(chimeHold(0.9, 0.75, 10*time.Second)); !deadline().Equal(want) {
			t.Fatalf("message %d: deadline %v after t0, want the pause, %v", i, deadline().Sub(t0), want.Sub(t0))
		}
	}
	sixth := t0.Add(6 * time.Second)
	h.m.heard(p, group, sixth, stillAnswer{}, 10*time.Second)
	if !deadline().Equal(sixth) {
		t.Fatalf("deadline %v after t0, want the sixth message, 6s", deadline().Sub(t0))
	}
	// Its record says how many messages came.
	if err := h.m.giveUp(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	if rec := lastReply(h); batchOf(t, rec)["heard"] != defaultChimeWithin {
		t.Fatalf("record %+v", rec)
	}
}

// A message whose judgment failed still counts towards judge.chime.within:
// it came, and the chat moved on. With within 2, the second such message has
// the agent speak up without waiting for a pause, and its record says two
// came.
func TestChimeWithinCountsFailedJudgments(t *testing.T) {
	t.Parallel()
	d := &decider{answer: chiming(0.9, 0)}
	pc := chimeProfile("luna", 0)
	pc.Judge.Chime.Within = 2
	h := newChiming(t, d, pc)
	first := h.message("Alice", "anyone tried the new Unity?")
	errc := make(chan error, 1)
	go func() { errc <- h.handle(first) }()
	eventually(t, "the wait to start", func() bool { return waitingToChime(h) })
	d.mu.Lock()
	d.err = errors.New("decision service unavailable")
	d.mu.Unlock()
	h.mustHandle(h.message("Bob", "anyway, dinner?"))
	h.mustHandle(h.message("Carol", "pasta again"))
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	if n := h.llm["luna"].count(); n != 1 {
		t.Fatalf("%d replies", n)
	}
	if b := batchOf(t, lastReply(h)); b["heard"] != 2 {
		t.Fatalf("batch %+v", b)
	}
}

// judge.chime.within keeps the message the agent means to add to among the
// last ten the judgments see: 1 to 9, unset taking 6.
func TestChimeWithinRange(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		within int
		ok     bool
	}{{-1, false}, {0, true}, {1, true}, {9, true}, {10, false}} {
		pc := chimeProfile("luna", 0)
		pc.Judge.Chime.Within = c.within
		_, err := New(Config{Profiles: []ProfileConfig{pc}}, func(string) (llm.Provider, error) { return &provider{}, nil }, nil)
		var se *otogi.SettingError
		if refused := errors.As(err, &se) && se.Path == "profiles[0].judge.chime.within"; refused == c.ok || (err != nil && !refused) {
			t.Errorf("within %d: err %v, want ok %v", c.within, err, c.ok)
		}
	}
}

// A call that comes just as a message judged with it has the agent give up
// is answered: the batch becomes one the agent was called for, and no longer
// counts the messages that came while it waited to speak up.
func TestChimeCalledAsItGivesUp(t *testing.T) {
	t.Parallel()
	h := newChiming(t, &decider{answer: chiming(0.9, 0.2)}, chimeProfile("luna", 0.7))
	p := h.m.profiles[0]
	now := time.Now()
	b := h.m.enter(p, entry{e: h.message("Alice", "anyone tried the new Unity?"), at: now, trigger: "chime", j: &judgment{Score: 0.9, Threshold: 0.55}}, 1, true, 3*time.Second, false)
	if b == nil {
		t.Fatal("the chime opened no batch")
	}
	h.m.heard(p, group, now, stillAnswer{score: 0.2, known: true}, 3*time.Second)
	if joined := h.m.enter(p, entry{e: h.message("Bob", "luna what do you think"), at: now, trigger: "decision", j: &judgment{Score: 0.9, Threshold: 0.7}}, 1, true, 3*time.Second, false); joined != nil {
		t.Fatal("the call opened a batch of its own")
	}
	if err := h.m.run(t.Context(), invocation{h: h}, b); err != nil {
		t.Fatal(err)
	}
	rec := lastReply(h)
	if n := h.llm["luna"].count(); n != 1 || rec["skipped"] != nil || rec["trigger"] != "decision" || !slices.Equal(batchOf(t, rec)["messages"].([]string), []string{"m1", "m2"}) ||
		batchOf(t, rec)["heard"] != nil {
		t.Fatalf("%d replies, record %+v", n, rec)
	}
}

// Chimes count in the agent's share, and one the share alone holds back is
// recorded.
func TestChimeHeldByTheShare(t *testing.T) {
	t.Parallel()
	d := &decider{answer: chiming(0.8, 0)}
	pc := chimeProfile("luna", 0)
	pc.Judge.Chime.Threshold = 0.55
	h := newChiming(t, d, pc)
	for i := 1; i <= 4; i++ {
		h.replayAgent(t, "luna", "chime", fmt.Sprint(i), i)
	}
	// Ten lines after them, luna is out of the conversation; each of the
	// five members has two.
	for _, who := range []string{"Alice", "Bob", "Carol", "Dave", "Erin"} {
		for i := 1; i <= 2; i++ {
			h.mustHandle(h.message(who, fmt.Sprintf("%s %d", who, i)))
		}
	}
	if n := h.llm["luna"].count(); n != 0 {
		t.Fatalf("%d replies before the candidate", n)
	}
	// luna 4 chimes, faded to 3.48; 4.86 people, a typical member of
	// 2.06: a share of 1.69 past the 0.77 they allow, the threshold
	// 0.55 + 0.3 × 0.92 = 0.827, past the 0.8 of this one.
	held := h.message("Alice", "Alice 3")
	h.mustHandle(held)
	if n := h.llm["luna"].count(); n != 0 || waitingToChime(h) {
		t.Fatalf("%d replies, waiting %v", n, waitingToChime(h))
	}
	r := h.host.records[len(h.host.records)-1]
	p, _ := r.Payload.(map[string]any)
	s, _ := p["share"].(shareOf)
	if r.Kind != "chat.held" || r.Event != held.ID || p["trigger"] != "chime" || p["score"] != 0.8 || p["base"] != 0.55 ||
		!near(p["threshold"].(float64), 0.826631863) || !near(s.Ratio, 1.689850861) || !near(s.Allowed, 0.76774465) || !near(s.People, 4.856510666) {
		t.Fatalf("held record %s %+v", r.Kind, r.Payload)
	}
}
