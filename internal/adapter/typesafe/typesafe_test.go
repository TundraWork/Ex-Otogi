package typesafe

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/TundraWork/Ex-Otogi/pkg/decision"
	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// jevReply is what Jev answered on 2026-11-23 to two questions.
const jevReply = `{"model": "jev-1.14.0", "answers": {"wake": {"type": "noul", "noul": 0.92}, "done": {"type": "noul", "noul": 0.48}}, "usage": {"input_tokens": 354, "output_tokens": 36}}`

// served is a provider whose API is handler, at a root with a path, as a
// gateway's would be.
func served(t *testing.T, handler http.HandlerFunc) *Provider {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	p, err := New(Config{Name: "jev", APIKey: "ts-key", BaseURL: srv.URL + "/v1/"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func asked() decision.Request {
	return decision.Request{
		State: map[string]any{"history": []map[string]string{{"sender": "Alice", "text": "水月你觉得呢"}}},
		Questions: map[string]decision.Question{
			"wake": {Instructions: "Is the last message addressed to Mizuki?", Criteria: &decision.Criteria{True: "It asks Mizuki", False: "It is to someone else"}},
			"done": {Instructions: "Has the sender finished?"},
		},
	}
}

// A decision is a POST to <root>/systemone with the key as a bearer token,
// carrying the model asked for, the state as JSON, and each question as a
// noul with its criteria when set, under the caller's IDs.
func TestRequest(t *testing.T) {
	var got map[string]any
	var auth, path string
	p := served(t, func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("Authorization"), r.Method+" "+r.URL.Path
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &got); err != nil {
			t.Errorf("request body: %v", err)
		}
		_, _ = io.WriteString(w, jevReply)
	})
	if _, _, err := p.Decide(context.Background(), "jev-1.14.0", asked()); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer ts-key" || path != "POST /v1/systemone" {
		t.Errorf("Authorization = %q, request = %q", auth, path)
	}
	want := `{"model":"jev-1.14.0","questions":{"done":{"instructions":"Has the sender finished?","type":"noul"},"wake":{"criteria":{"false":"It is to someone else","true":"It asks Mizuki"},"instructions":"Is the last message addressed to Mizuki?","type":"noul"}},"state":{"history":[{"sender":"Alice","text":"水月你觉得呢"}]}}`
	if b, _ := json.Marshal(got); string(b) != want {
		t.Errorf("request =\n%s\nwant\n%s", b, want)
	}
}

// Answers are the probabilities of yes; a question not answered is missing.
// The exchange has the model that answered, what was sent, the usage, the
// request's ID, and the reply as it came; questions keep the caller's IDs.
func TestAnswersAndExchange(t *testing.T) {
	p := served(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("x-typesafe-request-id", "req-1")
		_, _ = io.WriteString(w, `{"model": "jev-1.14.0", "answers": {"wake": {"type": "noul", "noul": 0.92}}, "usage": {"input_tokens": 300, "output_tokens": 18}}`)
	})
	got, ex, err := p.Decide(context.Background(), "jev-latest", asked())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["wake"] != 0.92 {
		t.Errorf("answers = %v, want only wake 0.92", got)
	}
	questions, _ := json.Marshal(ex.Questions)
	if ex.Model != "jev-1.14.0" || ex.Usage != (decision.Usage{InputTokens: 300, OutputTokens: 18}) || ex.RequestID != "req-1" || ex.Status != 200 ||
		!strings.Contains(string(ex.Reply), `"noul": 0.92`) || !strings.Contains(string(ex.State), "水月") || ex.IDs != nil ||
		!strings.Contains(string(questions), `"wake":{"type":"noul"`) {
		t.Errorf("exchange = %+v, questions %s", ex, questions)
	}
}

// A reply without a model keeps the one asked for.
func TestModelAskedFor(t *testing.T) {
	p := served(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"answers": {"wake": {"type": "noul", "noul": 0.5}}}`)
	})
	if _, ex, err := p.Decide(context.Background(), "jev-latest", asked()); err != nil || ex.Model != "jev-latest" {
		t.Errorf("model %q, %v", ex.Model, err)
	}
}

func TestErrors(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
		state  any
		want   error
		says   string
	}{
		{name: "state that is not JSON", state: func() {}, want: otogi.ErrInvalid, says: "typesafe jev: state"},
		{name: "401", status: 401, body: `{"detail": {"error_type": "authentication_error", "message": "Cannot authenticate with the server."}}`, want: otogi.ErrInvalid, says: "typesafe jev: HTTP 401: Cannot authenticate with the server."},
		{name: "400", status: 400, body: `{"detail": {"error_type": "api_usage_error", "message": "Invalid request."}}`, want: otogi.ErrInvalid, says: "HTTP 400: Invalid request."},
		{name: "429", status: 429, body: `{}`, want: otogi.ErrUnavailable, says: "HTTP 429: Too Many Requests"},
		{name: "500", status: 500, body: `oops`, want: otogi.ErrUnavailable, says: "HTTP 500"},
		{name: "not JSON", status: 200, body: `<html>`, want: otogi.ErrUnavailable, says: "reply"},
		{name: "no answers", status: 200, body: `{"model": "jev-1.14.0"}`, want: otogi.ErrUnavailable, says: "no answers"},
		{name: "answer of the wrong type", status: 200, body: `{"answers": {"wake": {"type": "noul", "noul": "high"}}}`, want: otogi.ErrUnavailable, says: "reply"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := served(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(c.status)
				_, _ = io.WriteString(w, c.body)
			})
			req := asked()
			if c.state != nil {
				req.State = c.state
			}
			_, ex, err := p.Decide(context.Background(), "jev-latest", req)
			if !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.says) {
				t.Errorf("err = %v, want %v saying %q", err, c.want, c.says)
			}
			if c.status != 0 && (ex.Status != c.status || string(ex.Reply) != c.body) {
				t.Errorf("exchange = status %d reply %q, want %d %q", ex.Status, ex.Reply, c.status, c.body)
			}
		})
	}
}

// A request is bounded by the caller's context and not retried.
func TestCanceled(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	p := served(t, func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
		<-release
	})
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := p.Decide(ctx, "jev-latest", asked()); !errors.Is(err, otogi.ErrUnavailable) || calls.Load() > 1 {
		t.Errorf("err = %v after %d calls, want ErrUnavailable", err, calls.Load())
	}
}

// The decision models are GET <root>/models, by name.
func TestListDecisionModels(t *testing.T) {
	var path string
	p := served(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.Method + " " + r.URL.Path + " " + r.Header.Get("Authorization")
		// As TypeSafe answered on 2026-11-30.
		_, _ = io.WriteString(w, `{"models":[{"name":"jev-latest","description":"The latest iteration of TypeSafe's System One Model: Jev","release_date":"2026-10-22T02:00:00+00:00"},{"name":"jev-preview","description":"Preview the next version of Jev before it gets promoted to jev-latest.","release_date":"2026-10-14T20:14:00+00:00"}]}`)
	})
	got, err := p.ListDecisionModels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []llm.Model{{ID: "jev-latest"}, {ID: "jev-preview"}}; !reflect.DeepEqual(got, want) || path != "GET /v1/models Bearer ts-key" {
		t.Errorf("models = %+v from %q", got, path)
	}
}

// A failed list says the status and TypeSafe's message.
func TestListDecisionModelsFails(t *testing.T) {
	p := served(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(401)
		_, _ = io.WriteString(w, `{"detail": {"message": "Cannot authenticate with the server."}}`)
	})
	_, err := p.ListDecisionModels(context.Background())
	var he *llm.HTTPError
	if !errors.As(err, &he) || he.Status != 401 || !errors.Is(err, otogi.ErrInvalid) || err.Error() != "typesafe jev: HTTP 401: Cannot authenticate with the server." {
		t.Errorf("err = %v", err)
	}
}

// Without a root, requests go to TypeSafe's; a key is required.
func TestNew(t *testing.T) {
	p, err := New(Config{Name: "typesafe", APIKey: "k"})
	if err != nil || p.base != DefaultBaseURL {
		t.Errorf("base %q, %v", p.base, err)
	}
	if _, err := New(Config{Name: "typesafe"}); err == nil {
		t.Error("no error without a key")
	}
}
