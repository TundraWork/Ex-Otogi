package gemini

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
	"time"

	"github.com/TundraWork/Ex-Otogi/pkg/decision"
	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// decisionServer is a fake POST v1beta/decisions that keeps what it was
// sent and answers as told.
type decisionServer struct {
	status   int
	reply    string
	block    bool // wait for the request to end
	requests atomic.Int32
	path     atomic.Value
	key      atomic.Value
	body     atomic.Value
}

func (s *decisionServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.requests.Add(1)
	s.path.Store(r.Method + " " + r.URL.Path)
	s.key.Store(r.Header.Get("x-goog-api-key"))
	b, _ := io.ReadAll(r.Body)
	s.body.Store(string(b))
	if s.block {
		<-r.Context().Done()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(s.status)
	_, _ = io.WriteString(w, s.reply)
}

func decisionProvider(t *testing.T, s *decisionServer) *Provider {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	rec := &recorder{}
	p, err := New(Config{Name: "gemini-free", APIKey: "key", BaseURL: srv.URL + "/v1beta", Recorder: rec, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if len(rec.records) > 0 {
			t.Errorf("a decision recorded %d records; the decision module records it", len(rec.records))
		}
	})
	return p
}

func askingEku() decision.Request {
	return decision.Request{
		State: map[string]any{"history": []map[string]string{{"sender": "Alice", "text": "艾可 <b> & c"}}},
		Questions: map[string]decision.Question{
			"wake.a1.m1":   {Instructions: "Is the last message addressed to Eku?", Criteria: &decision.Criteria{True: "It talks to Eku.", False: "It does not."}},
			"follow.a1.m1": {Instructions: "Does it carry on Eku's topic?"},
		},
	}
}

// The state goes as JSON text, unescaped; the questions go under q0, q1, …
// in the order of the caller's IDs, with the criteria renamed; the answers
// come back under the caller's IDs, and the exchange says what was sent.
func TestDecideSendsTheStateAsTextAndTheQuestionsUnderIDsGeminiTakes(t *testing.T) {
	t.Parallel()
	reply := `{"answers":{"q0":{"confidence":0.3,"noul":0.3,"type":"noul"},"q1":{"confidence":0.92,"noul":0.92,"type":"noul"},"q9":{"noul":0.5}},"usage":{"total_tokens":140,"total_input_tokens":140,"total_output_tokens":0}}`
	s := &decisionServer{status: 200, reply: reply}
	answers, ex, err := decisionProvider(t, s).Decide(context.Background(), "gemini-decision-1", askingEku())
	if err != nil {
		t.Fatal(err)
	}
	if got := s.path.Load(); got != "POST /v1beta/decisions" || s.key.Load() != "key" {
		t.Errorf("sent to %v with key %v", got, s.key.Load())
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(s.body.Load().(string)), &sent); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"model": "gemini-decision-1",
		"input": `{"history":[{"sender":"Alice","text":"艾可 <b> & c"}]}`,
		"questions": map[string]any{
			"q0": map[string]any{"type": "noul", "instructions": "Does it carry on Eku's topic?"},
			"q1": map[string]any{"type": "noul", "instructions": "Is the last message addressed to Eku?",
				"criteria": map[string]any{"true_description": "It talks to Eku.", "false_description": "It does not."}},
		},
	}
	if !reflect.DeepEqual(sent, want) {
		t.Errorf("sent\n%v\nwant\n%v", sent, want)
	}
	if !reflect.DeepEqual(answers, decision.Answers{"follow.a1.m1": 0.3, "wake.a1.m1": 0.92}) {
		t.Errorf("answers = %v", answers)
	}
	if ex.Model != "gemini-decision-1" || ex.RequestID != "" || ex.Status != 200 || string(ex.Reply) != reply ||
		string(ex.State) != `{"history":[{"sender":"Alice","text":"艾可 <b> & c"}]}` || ex.Usage != (decision.Usage{InputTokens: 140}) ||
		!reflect.DeepEqual(ex.IDs, map[string]string{"follow.a1.m1": "q0", "wake.a1.m1": "q1"}) {
		t.Errorf("exchange = %+v", ex)
	}
	questions, err := json.Marshal(ex.Questions)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(questions), `"wake.a1.m1":{"type":"noul","instructions":"Is the last message addressed to Eku?","criteria":{"true_description"`) {
		t.Errorf("questions recorded under the caller's IDs as sent: %s", questions)
	}
}

// Decisions go to the endpoint's base and version, the SDK's when it names
// none.
func TestDecisionsURL(t *testing.T) {
	t.Parallel()
	for endpoint, want := range map[string]string{
		"": "https://generativelanguage.googleapis.com/v1beta/decisions",
		"https://generativelanguage.googleapis.com/v1beta": "https://generativelanguage.googleapis.com/v1beta/decisions",
		"https://gateway.example/gemini":                   "https://gateway.example/gemini/v1beta/decisions",
		"https://gateway.example/gemini/v1alpha/":          "https://gateway.example/gemini/v1alpha/decisions",
	} {
		if got := decisionsURL(endpoint); got != want {
			t.Errorf("decisionsURL(%q) = %q, want %q", endpoint, got, want)
		}
	}
}

// A refusal is the request's, a rate limit or an outage unavailable; the
// error says Gemini's message, and the exchange keeps the status and the
// reply.
func TestDecideErrors(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		status int
		reply  string
		kind   error
		says   string
	}{
		{400, `{"error":{"message":"* CreateDecisionRequest.questions[a.b]: question IDs must be 1-64 characters matching [A-Za-z0-9_-]+\n","code":"invalid_request"}}`, otogi.ErrInvalid, "HTTP 400: * CreateDecisionRequest.questions[a.b]: question IDs must be"},
		{404, `{"error":{"message":"Requested model not found.","code":"not_found"}}`, otogi.ErrInvalid, "HTTP 404: Requested model not found."},
		{429, `{"error":{"message":"Resource has been exhausted","code":"rate_limited"}}`, otogi.ErrUnavailable, "HTTP 429: Resource has been exhausted"},
		{503, `upstream down`, otogi.ErrUnavailable, "HTTP 503: Service Unavailable"},
	} {
		s := &decisionServer{status: c.status, reply: c.reply}
		_, ex, err := decisionProvider(t, s).Decide(context.Background(), "gemini-decision-1", askingEku())
		var he *llm.HTTPError
		if !errors.Is(err, c.kind) || !errors.As(err, &he) || !strings.Contains(err.Error(), "gemini gemini-free: "+c.says) {
			t.Errorf("%d: err = %v", c.status, err)
		}
		if ex.Status != c.status || string(ex.Reply) != c.reply || ex.IDs == nil {
			t.Errorf("%d: exchange = %+v", c.status, ex)
		}
		if n := s.requests.Load(); n != 1 {
			t.Errorf("%d: %d requests; a decision is not retried", c.status, n)
		}
	}
}

// A reply with no answers is no decision: blocked, with the reason, or
// empty, as one that is not JSON.
func TestDecideWithoutAnswers(t *testing.T) {
	t.Parallel()
	for reply, says := range map[string]string{
		`{"answers":{},"prompt_feedback":{"block_reason":"SAFETY"}}`: "blocked: SAFETY",
		`{"usage":{"total_input_tokens":12}}`:                        "reply has no answers",
		`<html>`:                                                     "reply:",
	} {
		s := &decisionServer{status: 200, reply: reply}
		_, ex, err := decisionProvider(t, s).Decide(context.Background(), "gemini-decision-1", askingEku())
		if !errors.Is(err, otogi.ErrUnavailable) || !strings.Contains(err.Error(), says) || string(ex.Reply) != reply {
			t.Errorf("%s: err = %v, exchange = %+v", reply, err, ex)
		}
	}
}

// The caller's context bounds a decision: one it outlasts is unavailable.
func TestDecideCanceled(t *testing.T) {
	t.Parallel()
	s := &decisionServer{block: true}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, _, err := decisionProvider(t, s).Decide(ctx, "gemini-decision-1", askingEku())
	if !errors.Is(err, otogi.ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
}

// The decision models are the models that make decisions, with their input
// limit; they are not among the language models.
func TestListDecisionModels(t *testing.T) {
	t.Parallel()
	s := &modelsServer{pages: map[string]string{"": `{"models":[
		{"name":"models/gemini-3.5-flash","inputTokenLimit":1048576,"outputTokenLimit":65536,"supportedGenerationMethods":["generateContent"]},
		{"name":"models/gemini-decision-1","displayName":"Gemini Decision 1","inputTokenLimit":262144,"outputTokenLimit":1,"supportedGenerationMethods":["createDecision"]}
	]}`}}
	p := listProvider(t, s)
	got, err := p.ListDecisionModels(context.Background())
	if want := []llm.Model{{ID: "gemini-decision-1", DisplayName: "Gemini Decision 1", InputTokens: 262144}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("decision models = %+v, %v; want %+v", got, err, want)
	}
	language, err := p.ListModels(context.Background())
	if err != nil || len(language) != 1 || language[0].ID != "gemini-3.5-flash" {
		t.Errorf("language models = %+v, %v", language, err)
	}
}
