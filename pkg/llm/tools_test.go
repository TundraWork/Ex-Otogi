package llm

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// script is a provider answering each Generate with the next response,
// streaming its text as one partial, and keeping the requests.
type script struct {
	responses []Response
	requests  []Request
}

func (s *script) Generate(_ context.Context, req Request, partial func(otogi.Message) error) (Response, error) {
	s.requests = append(s.requests, req)
	resp := s.responses[min(len(s.requests), len(s.responses))-1]
	if partial != nil && len(resp.Turn.Content.Parts) > 0 {
		if err := partial(resp.Turn.Content); err != nil {
			return Response{}, err
		}
	}
	return resp, nil
}

func say(text string, calls ...Call) Response {
	r := Response{Turn: Turn{Role: RoleModel, Calls: calls}, Usage: Usage{Input: 10, Output: 1}}
	if text != "" {
		r.Turn.Content = otogi.TextMessage(text)
	}
	if len(calls) > 0 {
		r.Finish = FinishToolCalls
	}
	return r
}

type toolFunc func(args json.RawMessage) (any, error)

func (f toolFunc) Function() Function {
	return Function{Name: "add", Description: "adds a and b", Parameters: json.RawMessage(`{"type":"object"}`)}
}
func (f toolFunc) Call(_ context.Context, _ otogi.Event, args json.RawMessage) (any, error) {
	return f(args)
}

var add = toolFunc(func(args json.RawMessage) (any, error) {
	var in struct{ A, B int }
	if err := json.Unmarshal(args, &in); err != nil {
		return nil, err
	}
	return map[string]int{"sum": in.A + in.B}, nil
})

func TestRunRunsCallsUntilTheModelAnswers(t *testing.T) {
	t.Parallel()
	p := &script{responses: []Response{
		say("Checking.", Call{ID: "c1", Name: "add", Args: json.RawMessage(`{"a":1,"b":2}`)}),
		say("It is 3."),
	}}
	var partials []string
	var calls []CallRecord
	out, err := Run(context.Background(), p, Request{Model: "m", Tools: []ToolSpec{{Builtin: BuiltinWebSearch}}}, map[string]Tool{"add": add}, otogi.Event{}, Limits{Rounds: 4, Reserve: 2},
		func(m otogi.Message) error { partials = append(partials, m.PlainText()); return nil }, nil,
		func(c CallRecord) { calls = append(calls, c) })
	if err != nil {
		t.Fatal(err)
	}
	if got := out.Reply.PlainText(); got != "Checking.\n\nIt is 3." || out.Last.PlainText() != got {
		t.Errorf("reply %q", got)
	}
	if strings.Join(partials, "|") != "Checking.|Checking.\n\nIt is 3." {
		t.Errorf("partials %q", partials)
	}
	if len(out.Turns) != 3 || out.Turns[1].Role != RoleTool || string(out.Turns[1].Results[0].Output) != `{"sum":3}` || out.Usage.Input != 20 {
		t.Fatalf("turns %+v usage %+v", out.Turns, out.Usage)
	}
	second := p.requests[1]
	if len(second.Turns) != 2 || len(second.Tools) != 2 || second.Tools[0].Builtin != BuiltinWebSearch || second.Tools[1].Function.Name != "add" {
		t.Fatalf("second request %+v", second)
	}
	if len(calls) != 1 || calls[0].Result.Error != "" {
		t.Fatalf("calls %+v", calls)
	}
}

// say takes what the model said before its calls run; the reply then starts
// over, and a round that said nothing gives say nothing.
func TestRunSaysBeforeCalls(t *testing.T) {
	t.Parallel()
	p := &script{responses: []Response{
		say("Let me check.", Call{ID: "c1", Name: "add", Args: json.RawMessage(`{"a":1,"b":2}`)}),
		say("And one more.", Call{ID: "c2", Name: "add", Args: json.RawMessage(`{"a":3,"b":4}`)}),
		say("It is 3, and 7."),
	}}
	var events []string
	tools := map[string]Tool{"add": toolFunc(func(args json.RawMessage) (any, error) {
		events = append(events, "call")
		return add(args)
	})}
	out, err := Run(context.Background(), p, Request{}, tools, otogi.Event{}, Limits{Rounds: 4, Reserve: 2},
		func(m otogi.Message) error { events = append(events, "partial:"+m.PlainText()); return nil },
		func(m otogi.Message) error { events = append(events, "say:"+m.PlainText()); return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Only the first words go out early; later ones stay with the answer.
	want := "partial:Let me check.|say:Let me check.|call|partial:And one more.|call|partial:And one more.\n\nIt is 3, and 7."
	if got := strings.Join(events, "|"); got != want {
		t.Errorf("events %q, want %q", got, want)
	}
	if out.Reply.PlainText() != "Let me check.\n\nAnd one more.\n\nIt is 3, and 7." || out.Last.PlainText() != "And one more.\n\nIt is 3, and 7." {
		t.Errorf("reply %q, last %q", out.Reply.PlainText(), out.Last.PlainText())
	}

	gone := errors.New("gone")
	p = &script{responses: []Response{say("Let me check.", Call{ID: "c1", Name: "add", Args: json.RawMessage(`{}`)})}}
	_, err = Run(context.Background(), p, Request{}, tools, otogi.Event{}, Limits{Rounds: 4, Reserve: 2}, nil, func(otogi.Message) error { return gone }, nil)
	if !errors.Is(err, gone) {
		t.Fatalf("a failed say: %v", err)
	}
}

// A blocked response's words, which may be the provider's own refusal, are
// not in Reply or Last; Final and Turns keep them.
func TestRunLeavesBlockedWordsOutOfTheReply(t *testing.T) {
	t.Parallel()
	refused := say("Sorry, I can't.")
	refused.Finish, refused.Reason = FinishBlocked, "content_filter"
	p := &script{responses: []Response{
		say("Let me check.", Call{ID: "c1", Name: "add", Args: json.RawMessage(`{"a":1,"b":2}`)}),
		say("Found it.", Call{ID: "c2", Name: "add", Args: json.RawMessage(`{"a":3,"b":4}`)}),
		refused,
	}}
	out, err := Run(context.Background(), p, Request{}, map[string]Tool{"add": add}, otogi.Event{}, Limits{Rounds: 4, Reserve: 2},
		nil, func(otogi.Message) error { return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.Reply.PlainText() != "Let me check.\n\nFound it." || out.Last.PlainText() != "Found it." {
		t.Errorf("reply %q, last %q", out.Reply.PlainText(), out.Last.PlainText())
	}
	if out.Final.Turn.Content.PlainText() != "Sorry, I can't." || out.Turns[len(out.Turns)-1].Content.PlainText() != "Sorry, I can't." {
		t.Errorf("final %q, turns %+v", out.Final.Turn.Content.PlainText(), out.Turns)
	}
}

// A round whose calls all ran, all end the reply, and all succeeded ends Run
// without asking the model again; any other round goes on as usual.
func TestRunEndsAfterEndingTools(t *testing.T) {
	t.Parallel()
	var runs []string
	pick := NewEndingTool(Function{Name: "pick", Parameters: json.RawMessage(`{"type":"object"}`)},
		func(_ context.Context, _ otogi.Event, args json.RawMessage) (any, error) {
			runs = append(runs, "pick"+string(args))
			if string(args) == `{"n":9}` {
				return nil, errors.New("there is no 9")
			}
			return map[string]bool{"sent": true}, nil
		})
	tools := map[string]Tool{"pick": pick, "add": add}
	call := func(id, name, args string) Call { return Call{ID: id, Name: name, Args: json.RawMessage(args)} }

	t.Run("ending calls only", func(t *testing.T) {
		runs = nil
		p := &script{responses: []Response{say("Here you go.", call("c1", "pick", `{"n":1}`), call("c2", "pick", `{"n":2}`))}}
		var said []string
		out, err := Run(context.Background(), p, Request{}, tools, otogi.Event{}, Limits{Rounds: 4, Reserve: 2}, nil,
			func(m otogi.Message) error { said = append(said, m.PlainText()); return nil }, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.requests) != 1 || len(runs) != 2 {
			t.Fatalf("requests %d, runs %q", len(p.requests), runs)
		}
		// The words still go out first, and the thread ends with the results.
		if strings.Join(said, "|") != "Here you go." || out.Reply.PlainText() != "Here you go." || len(out.Last.Parts) != 0 {
			t.Errorf("said %q, reply %q, last %q", said, out.Reply.PlainText(), out.Last.PlainText())
		}
		if len(out.Turns) != 2 || out.Turns[1].Role != RoleTool || string(out.Turns[1].Results[0].Output) != `{"sent":true}` || len(out.Final.Turn.Calls) != 2 {
			t.Fatalf("turns %+v, final %+v", out.Turns, out.Final)
		}
	})
	t.Run("with another call", func(t *testing.T) {
		p := &script{responses: []Response{say("", call("c1", "pick", `{"n":1}`), call("c2", "add", `{"a":1,"b":2}`)), say("It is 3.")}}
		out, err := Run(context.Background(), p, Request{}, tools, otogi.Event{}, Limits{Rounds: 4, Reserve: 2}, nil, nil, nil)
		if err != nil || len(p.requests) != 2 || out.Reply.PlainText() != "It is 3." {
			t.Fatalf("err %v, requests %d, reply %q", err, len(p.requests), out.Reply.PlainText())
		}
	})
	t.Run("a failed ending call", func(t *testing.T) {
		p := &script{responses: []Response{say("", call("c1", "pick", `{"n":9}`)), say("Never mind.")}}
		out, err := Run(context.Background(), p, Request{}, tools, otogi.Event{}, Limits{Rounds: 4, Reserve: 2}, nil, nil, nil)
		if err != nil || len(p.requests) != 2 || out.Turns[1].Results[0].Error != "there is no 9" || out.Reply.PlainText() != "Never mind." {
			t.Fatalf("err %v, requests %d, turns %+v", err, len(p.requests), out.Turns)
		}
	})
	t.Run("told to wrap up", func(t *testing.T) {
		runs = nil
		p := &script{responses: []Response{say("", call("c1", "pick", `{"n":1}`)), say("Done.")}}
		out, err := Run(context.Background(), p, Request{}, tools, otogi.Event{}, Limits{Rounds: 0, Reserve: 2}, nil, nil, nil)
		// The call never ran, so it ends nothing: the model answers again.
		if err != nil || len(runs) != 0 || len(p.requests) != 2 || out.WrappedUp != WrapUpRounds || out.Reply.PlainText() != "Done." {
			t.Fatalf("err %v, runs %q, requests %d, wrapped up %q", err, runs, len(p.requests), out.WrappedUp)
		}
	})
}

func TestRunAnswersFailingCallsWithErrors(t *testing.T) {
	t.Parallel()
	failing := toolFunc(func(json.RawMessage) (any, error) { return nil, errors.New("no such chat") })
	panicking := toolFunc(func(json.RawMessage) (any, error) { panic("boom") })
	p := &script{responses: []Response{
		say("", Call{ID: "1", Name: "missing"}, Call{ID: "2", Name: "fail"}, Call{ID: "3", Name: "panic"}),
		say("Sorry."),
	}}
	var calls []CallRecord
	out, err := Run(context.Background(), p, Request{}, map[string]Tool{"fail": failing, "panic": panicking}, otogi.Event{}, Limits{Rounds: 4, Reserve: 2}, nil, nil, func(c CallRecord) { calls = append(calls, c) })
	if err != nil {
		t.Fatal(err)
	}
	results := out.Turns[1].Results
	if !strings.Contains(results[0].Error, `no function "missing"`) || results[1].Error != "no such chat" || !strings.Contains(results[2].Error, "boom") || strings.Contains(results[2].Error, "goroutine") {
		t.Fatalf("results %+v", results)
	}
	if calls[2].Panic == "" || !strings.Contains(calls[2].Panic, "goroutine") {
		t.Fatalf("panic not recorded: %+v", calls[2])
	}
}

func TestRunLimitsRounds(t *testing.T) {
	t.Parallel()
	runs := 0
	counting := toolFunc(func(json.RawMessage) (any, error) { runs++; return "ok", nil })
	p := &script{responses: []Response{say("", Call{ID: "c", Name: "add"})}}
	out, err := Run(context.Background(), p, Request{}, map[string]Tool{"add": counting}, otogi.Event{}, Limits{Rounds: 2, Reserve: 2}, nil, nil, nil)
	if !errors.Is(err, otogi.ErrUnavailable) || runs != 2 || len(p.requests) != 4 {
		t.Fatalf("err %v, runs %d, requests %d", err, runs, len(p.requests))
	}
	if last := out.Turns[len(out.Turns)-2]; !strings.Contains(last.Results[0].Error, "too many") || out.WrappedUp != WrapUpRounds {
		t.Fatalf("over-limit calls answered %+v", last.Results)
	}
}

// A reply near its deadline gets no more calls: the model answers with
// what it has while there is time.
func TestRunWrapsUpBeforeTheDeadline(t *testing.T) {
	t.Parallel()
	runs := 0
	counting := toolFunc(func(json.RawMessage) (any, error) { runs++; return "ok", nil })
	p := &script{responses: []Response{say("", Call{ID: "c", Name: "add"}), say("Here is what I found.")}}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	slow := providerFunc(func(ctx context.Context, req Request, partial func(otogi.Message) error) (Response, error) {
		time.Sleep(30 * time.Millisecond)
		return p.Generate(ctx, req, partial)
	})
	out, err := Run(ctx, slow, Request{}, map[string]Tool{"add": counting}, otogi.Event{}, Limits{Rounds: 8, Reserve: 2}, nil, nil, nil)
	if err != nil || runs != 0 || out.WrappedUp != WrapUpTime || out.Reply.PlainText() != "Here is what I found." {
		t.Fatalf("err %v, runs %d, wrapped up %q, reply %q", err, runs, out.WrappedUp, out.Reply.PlainText())
	}
	if res := out.Turns[1].Results[0]; !strings.Contains(res.Error, "no time") {
		t.Fatalf("call answered %+v", res)
	}
}

type providerFunc func(context.Context, Request, func(otogi.Message) error) (Response, error)

func (f providerFunc) Generate(ctx context.Context, req Request, partial func(otogi.Message) error) (Response, error) {
	return f(ctx, req, partial)
}

func TestRunStopsWhenPartialFails(t *testing.T) {
	t.Parallel()
	p := &script{responses: []Response{say("hi")}}
	gone := errors.New("gone")
	if _, err := Run(context.Background(), p, Request{}, nil, otogi.Event{}, Limits{Rounds: 1, Reserve: 2}, func(otogi.Message) error { return gone }, nil, nil); !errors.Is(err, gone) {
		t.Fatalf("err %v", err)
	}
}

func TestJoinMergesAdjacentText(t *testing.T) {
	t.Parallel()
	a := otogi.TextMessage("one")
	a.Parts[0].Annotations = []otogi.Annotation{{Offset: 0, Length: 3, Kind: otogi.AnnotationBold}}
	a.Relations = []otogi.Relation{{Kind: otogi.RelationReply}}
	b := otogi.TextMessage("two")
	b.Parts[0].Annotations = []otogi.Annotation{{Offset: 0, Length: 3, Kind: otogi.AnnotationItalic}}
	image := otogi.Part{ID: "i", Kind: otogi.PartMedia, Media: &otogi.Media{Role: otogi.MediaImage}}
	b.Parts, b.Roots = append(b.Parts, image), append(b.Roots, "i")
	got := Join(a, b)
	if err := got.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(got.Parts) != 2 || got.Parts[0].Text != "one\n\ntwo" || got.Parts[0].Annotations[1].Offset != 5 || got.Parts[1].Kind != otogi.PartMedia || len(got.Relations) != 1 {
		t.Fatalf("joined %+v", got)
	}
	if a.Parts[0].Text != "one" || len(a.Parts[0].Annotations) != 1 {
		t.Fatal("Join changed its input")
	}
}

func TestRunShowsMedia(t *testing.T) {
	t.Parallel()
	png := otogi.Media{
		Role: otogi.MediaImage, MediaType: "image/png",
		Source: otogi.MediaSource{Kind: otogi.MediaSourceInline, Inline: []byte("png")},
	}
	look := toolFunc(func(json.RawMessage) (any, error) {
		return Shown{Output: map[string]string{"id": "abc"}, Media: []otogi.Media{png}}, nil
	})
	p := &script{responses: []Response{
		say("", Call{ID: "c1", Name: "add", Args: json.RawMessage(`{}`)}),
		say("Seen."),
	}}
	if _, err := Run(context.Background(), p, Request{}, map[string]Tool{"add": look}, otogi.Event{}, Limits{Rounds: 4}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	turns := p.requests[1].Turns
	got := turns[len(turns)-1].Results[0]
	if string(got.Output) != `{"id":"abc"}` || len(got.Media) != 1 || got.Media[0].MediaType != "image/png" || string(got.Media[0].Source.Inline) != "png" {
		t.Errorf("result %+v", got)
	}
}

func TestRunPlainResultHasNoMedia(t *testing.T) {
	t.Parallel()
	p := &script{responses: []Response{
		say("", Call{ID: "c1", Name: "add", Args: json.RawMessage(`{"a":1,"b":2}`)}),
		say("3."),
	}}
	if _, err := Run(context.Background(), p, Request{}, map[string]Tool{"add": add}, otogi.Event{}, Limits{Rounds: 4}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	turns := p.requests[1].Turns
	got := turns[len(turns)-1].Results[0]
	if string(got.Output) != `{"sum":3}` || got.Media != nil {
		t.Errorf("result %+v", got)
	}
}
