package chat

import (
	"context"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/TundraWork/Ex-Otogi/pkg/decision"
	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// addresseesProfile judges whom messages talk to, asking about people of
// the members who spoke last.
func addresseesProfile(name string, people int) ProfileConfig {
	pc := judgedProfile(name, 0.8)
	pc.Judge.Addressees = &AddresseesConfig{People: people}
	return pc
}

// mentioning has the message's text mention each of names, by the actor ID
// the harness gives them.
func mentioning(names ...string) func(*otogi.Event) {
	return func(e *otogi.Event) {
		var text strings.Builder
		var annotations []otogi.Annotation
		for _, n := range names {
			annotations = append(annotations, otogi.Annotation{Offset: text.Len(), Length: 1 + len(n), Kind: otogi.AnnotationMention, Target: "user:" + n})
			text.WriteString("@" + n + " ")
		}
		text.WriteString(e.Message.PlainText())
		e.Message.Parts = []otogi.Part{{Kind: otogi.PartText, Text: text.String(), Annotations: annotations}}
	}
}

func (h *harness) addresseesOf(source string) []addressee {
	h.t.Helper()
	l, found, err := h.m.store.message(context.Background(), otogi.Destination{Platform: "telegram", Account: "main", Conversation: "chat:1"}, source)
	if err != nil || !found {
		h.t.Fatalf("message %s: found %v, err %v", source, found, err)
	}
	return l.Addressees
}

// A judged message is asked whom it talks to: the agent, the members who
// spoke last but the sender, whoever wrote the message it quotes, and
// whoever it mentions who has spoken in the chat, past people or not, those
// not in history by name. The answers are kept with it, surest first, the
// agent's with its wake threshold, and the reply shows those passing after
// the sender.
func TestAddresseesAsked(t *testing.T) {
	d := &decider{scores: map[string]float64{"a1": 0.1}}
	h := newJudged(t, d, addresseesProfile("luna", 2))
	h.mustHandle(h.message("Dave", "dave here")) // m1, out of history by m13
	h.mustHandle(h.message("Erin", "erin here")) // m2, likewise
	for i := range 10 {                          // m3 to m12
		h.mustHandle(h.message([]string{"Gina", "Alice", "Bob", "Carol"}[i%4], "chatting"))
	}
	scores := map[string]float64{"to.a1": 0.85, "to.u1": 0.6, "to.u4": 0.3, "to.u5": 0.9, "to.u3": 0.2, "to.u6": 0.5}
	d.answer = func(id string, req decision.Request) (float64, bool) {
		if !strings.HasSuffix(asked(id, req), "what about it") {
			return 0, false
		}
		s, ok := scores[id[:strings.LastIndex(id, ".")]]
		return s, ok
	}
	n := len(d.requests)
	h.mustHandle(h.message("Bob", "what about it", replyingTo("m1"), mentioning("Carol", "Erin", "Frank", "Bob")))
	req := d.requests[n]
	var ids []string
	for id := range req.Questions {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	// History is m4 to m13: Alice is u1, Bob u2, Carol u3, Gina u4, and Alice
	// and Gina spoke last. Dave, quoted, and Erin, mentioned, come after;
	// Frank never spoke, and Bob sent it.
	if want := []string{"to.a1.m10", "to.u1.m10", "to.u3.m10", "to.u4.m10", "to.u5.m10", "to.u6.m10"}; !slices.Equal(ids, want) {
		t.Fatalf("questions %v, want %v", ids, want)
	}
	for id, who := range map[string]string{
		"to.a1.m10": "talking to agent a1?",
		"to.u3.m10": "talking to member u3?",
		"to.u5.m10": "talking to Dave, whose message it replies to (replying_to)?",
		"to.u6.m10": "talking to the member @-mentioned as Erin, who has no message in history?",
	} {
		if q := req.Questions[id].Instructions; !strings.Contains(q, who) || strings.Contains(q, "agent's rules") != (id == "to.a1.m10") {
			t.Errorf("%s: %q", id, q)
		}
	}
	want := []addressee{{Name: "Dave", P: 0.9}, {Name: "luna", P: 0.85, Wake: 0.8}, {Name: "Alice", P: 0.6}, {Name: "Erin", P: 0.5}, {Name: "Gina", P: 0.3}, {Name: "Carol", P: 0.2}}
	if got := h.addresseesOf("m13"); !reflect.DeepEqual(got, want) {
		t.Fatalf("kept %+v, want %+v", got, want)
	}
	reply := h.llm["luna"].requests[len(h.llm["luna"].requests)-1]
	if text := lastUserText(reply); !strings.Contains(text, "Bob → Dave, luna, Alice, Erin: @Carol @Erin @Frank @Bob what about it") {
		t.Errorf("turn %q", text)
	}
	if !strings.Contains(reply.System, aboutAddressees) {
		t.Errorf("system %q", reply.System)
	}
}

// The chat lines show a member the judgment was at least mark sure of, and
// an agent only when its wake judgment passed.
func TestAddresseesMarked(t *testing.T) {
	d := &decider{scores: map[string]float64{"a1": 0.1}}
	h := newJudged(t, d, addresseesProfile("luna", 4))
	h.mustHandle(h.message("Bob", "anyone around"))
	scores := map[string]map[string]float64{"i am": {"to.a1": 0.7, "to.u1": 0.6}, "so what": {"to.a1": 0.9}}
	d.answer = func(id string, req decision.Request) (float64, bool) {
		s, ok := scores[asked(id, req)][id[:strings.LastIndex(id, ".")]]
		return s, ok
	}
	h.mustHandle(h.message("Alice", "i am"))
	if got, want := h.addresseesOf("m2"), []addressee{{Name: "luna", P: 0.7, Wake: 0.8}, {Name: "Bob", P: 0.6}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("kept %+v, want %+v", got, want)
	}
	if len(h.llm["luna"].requests) != 0 {
		t.Fatal("a judgment under the wake threshold woke the agent")
	}
	h.mustHandle(h.message("Carol", "so what"))
	if len(h.llm["luna"].requests) != 1 {
		t.Fatal("the agent did not wake")
	}
	text := lastUserText(h.llm["luna"].requests[0])
	if !strings.Contains(text, "Alice → Bob: i am") || strings.Contains(text, "Bob →") {
		t.Errorf("turn %q", text)
	}
}

// The agent's entry keeps its wake threshold times the sender's factor, so
// that the chat lines show it exactly when the message woke it: at 0.75,
// under 0.8, a message from someone whose factor is 0.9 shows it.
func TestAddresseesMarkedWithFactor(t *testing.T) {
	d := &decider{scores: map[string]float64{"a1": 0.1}}
	h := newJudged(t, d, addresseesProfile("luna", 4))
	h.know(PersonConfig{User: "telegram:user:Owner", ThresholdFactor: 0.9})
	h.mustHandle(h.message("Bob", "anyone around"))
	scores := map[string]map[string]float64{"i am": {"to.a1": 0.75}, "so what": {"to.a1": 0.9}}
	d.answer = func(id string, req decision.Request) (float64, bool) {
		s, ok := scores[asked(id, req)][id[:strings.LastIndex(id, ".")]]
		return s, ok
	}
	h.mustHandle(h.message("Owner", "i am"))
	got := h.addresseesOf("m2")
	if len(got) != 1 || got[0].Name != "luna" || got[0].P != 0.75 || math.Abs(got[0].Wake-0.72) > 1e-9 {
		t.Fatalf("kept %+v, want luna at 0.75 with wake 0.72", got)
	}
	if len(h.llm["luna"].requests) != 1 || !strings.Contains(lastUserText(h.llm["luna"].requests[0]), "Owner → luna: i am") {
		t.Fatalf("the message woke %d replies, turn %q", len(h.llm["luna"].requests), lastUserText(h.llm["luna"].requests[0]))
	}
	h.mustHandle(h.message("Carol", "so what"))
	if text := lastUserText(h.llm["luna"].requests[1]); !strings.Contains(text, "Owner → luna: i am") {
		t.Errorf("chat lines %q", text)
	}
}

// With several agents in the chat, a message is asked about as many members
// as the agent asking for most.
func TestAddresseesSeveralAgents(t *testing.T) {
	d := &decider{scores: map[string]float64{"a1": 0.1, "a2": 0.1}}
	h := newJudged(t, d, addresseesProfile("luna", 1), addresseesProfile("mizuki", 2))
	for _, who := range []string{"Alice", "Bob", "Carol"} {
		h.mustHandle(h.message(who, "chatting"))
	}
	h.mustHandle(h.message("Dave", "hm"))
	var ids []string
	for id := range d.requests[len(d.requests)-1].Questions {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	if want := []string{"to.a1.m4", "to.a2.m4", "to.u2.m4", "to.u3.m4"}; !slices.Equal(ids, want) {
		t.Fatalf("questions %v, want %v", ids, want)
	}
}

// Without judge.addressees the agent's own answer is still kept, but no
// member is asked about and nothing is shown. A failed request keeps
// nothing.
func TestAddresseesOff(t *testing.T) {
	d := &decider{scores: map[string]float64{"a1": 0.9}}
	h := newJudged(t, d, judgedProfile("luna", 0.8))
	h.mustHandle(h.message("Bob", "hello"))
	h.mustHandle(h.message("Alice", "what do you think"))
	if q := d.requests[1].Questions; len(q) != 1 {
		t.Fatalf("questions %v", q)
	}
	if got, want := h.addresseesOf("m2"), []addressee{{Name: "luna", P: 0.9, Wake: 0.8}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("kept %+v, want %+v", got, want)
	}
	reply := h.llm["luna"].requests[len(h.llm["luna"].requests)-1]
	if text := lastUserText(reply); strings.Contains(text, "→") || strings.Contains(reply.System, aboutAddressees) {
		t.Errorf("turn %q, system %q", text, reply.System)
	}

	d.err = errors.New("unavailable")
	h.mustHandle(h.message("Bob", "and now"))
	if got := h.addresseesOf("m3"); got != nil {
		t.Errorf("kept %+v after a failed request", got)
	}
}

// judge.addressees needs judge.wake, and asks about 1 to 9 people, unset
// taking 4.
func TestAddresseesConfig(t *testing.T) {
	t.Parallel()
	providers := func(string) (llm.Provider, error) { return &provider{}, nil }
	for _, c := range []struct {
		people int
		wake   bool
		refuse string // where it is refused; "" when it is not
	}{{0, true, ""}, {1, true, ""}, {9, true, ""}, {-1, true, ".people"}, {10, true, ".people"}, {4, false, ""}} {
		pc := addresseesProfile("luna", c.people)
		if !c.wake {
			pc.Judge.Wake, c.refuse = nil, "profiles[0].judge.addressees"
		} else if c.refuse != "" {
			c.refuse = "profiles[0].judge.addressees" + c.refuse
		}
		_, err := New(Config{Profiles: []ProfileConfig{pc}}, providers, nil)
		var se *otogi.SettingError
		if refused := errors.As(err, &se) && se.Path == c.refuse; c.refuse == "" && err != nil || c.refuse != "" && !refused {
			t.Errorf("people %d, wake %v: err %v, want a refusal at %q", c.people, c.wake, err, c.refuse)
		}
	}
	p := addresseesProfile("luna", 0)
	m, err := New(Config{Profiles: []ProfileConfig{p}}, providers, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.byName["luna"]; got.people != 4 || got.mark != 0.5 || got.wake != 0.8 {
		t.Errorf("people %d, mark %v, wake %v", got.people, got.mark, got.wake)
	}
}

// The lines between the messages a batch answers show whom they talk to.
func TestAddresseesInBatch(t *testing.T) {
	ctx := context.Background()
	h := newJudged(t, &decider{}, addresseesProfile("luna", 4))
	first, between, last := h.message("Alice", "one"), h.message("Bob", "two"), h.message("Alice", "three")
	for _, e := range []otogi.Event{first, between, last} {
		if err := h.m.store.record(ctx, e.Destination(), transcriptLine(e)); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.m.store.address(ctx, between.Destination(), "m2", []addressee{{Name: "Alice", P: 0.9}}); err != nil {
		t.Fatal(err)
	}
	content, _, _, err := h.m.askContent(ctx, invocation{h: h}, ask{p: h.m.byName["luna"], msgs: []otogi.Event{first, last}}, h.now)
	if err != nil {
		t.Fatal(err)
	}
	if text := content.PlainText(); !strings.Contains(text, "Bob → Alice: two") {
		t.Errorf("turn %q", text)
	}
}

// With judge.addressees, a message judged at least others sure to talk to
// another member is no follow-up, unless the judgment was at least mark sure
// it talks to the agent too; without, its follow-up judgment decides alone.
func TestAddresseesStopFollow(t *testing.T) {
	for _, c := range []struct {
		name       string
		addressees bool
		toAgent    float64
		toOther    float64
		replied    bool
	}{
		{"to another member", true, 0.3, 0.9, false},
		{"to the agent too", true, 0.6, 0.9, true},
		{"not sure enough it is to another", true, 0.3, 0.6, true},
		{"whom not judged", false, 0.3, 0.9, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			pc := followProfile("luna", 0.8, 0.5)
			if c.addressees {
				pc.Judge.Addressees = &AddresseesConfig{}
			}
			d := &decider{follow: map[string]float64{"a1": 0.9}}
			d.answer = func(id string, _ decision.Request) (float64, bool) {
				switch {
				case strings.HasPrefix(id, "to.a1."):
					return c.toAgent, true
				case strings.HasPrefix(id, "to.u"):
					return c.toOther, true
				}
				return 0, false
			}
			h := newJudged(t, d, pc)
			h.mustHandle(h.message("Bob", "anyone up?"))
			h.replayAgent(t, "luna", "follow", "I am!", 1)
			h.mustHandle(h.message("Alice", "Bob, what are you doing?"))
			if got := len(h.llm["luna"].requests) == 1; got != c.replied {
				t.Fatalf("replied %v, want %v; questions %v", got, c.replied, questionsOf(d, len(d.requests)-1))
			}
		})
	}
}
