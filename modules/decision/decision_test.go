package decision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TundraWork/Ex-Otogi/internal/settingstest"
	contract "github.com/TundraWork/Ex-Otogi/pkg/decision"
	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

type host struct {
	otogi.Host
	mu       sync.Mutex
	records  []otogi.Record
	provided map[string]any
}

func (h *host) Logger() *slog.Logger { return slog.New(slog.DiscardHandler) }

func (h *host) Record(_ context.Context, r otogi.Record) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r)
}

func (h *host) Provide(name string, service any) error {
	h.provided[name] = service
	return nil
}

func (h *host) Service(name string) (any, bool) {
	s, ok := h.provided[name]
	return s, ok
}

// provider is a decision provider that answers as told and keeps what it
// was asked.
type provider struct {
	answers  contract.Answers
	exchange contract.Exchange
	err      error
	block    bool // wait for the context to end

	asked    int
	model    string
	deadline time.Duration
}

func (p *provider) Decide(ctx context.Context, model string, _ contract.Request) (contract.Answers, contract.Exchange, error) {
	p.asked++
	p.model = model
	if d, ok := ctx.Deadline(); ok {
		p.deadline = time.Until(d)
	}
	if p.block {
		<-ctx.Done()
		return nil, contract.Exchange{Model: model}, fmt.Errorf("typesafe jev: %w: %w", ctx.Err(), otogi.ErrUnavailable)
	}
	return p.answers, p.exchange, p.err
}

func (*provider) ListDecisionModels(context.Context) ([]llm.Model, error) { return nil, nil }

// started returns a started module whose providers are those given by
// name, and its host.
func started(t *testing.T, providers map[string]*provider, cfg Config) (*Module, *host) {
	t.Helper()
	m, err := New(cfg, func(name string) (contract.Provider, error) {
		p, ok := providers[name]
		if !ok {
			return nil, fmt.Errorf("provider %q is not among the providers set in Models", name)
		}
		return p, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	h := &host{provided: map[string]any{}}
	if err := m.Start(context.Background(), h); err != nil {
		t.Fatal(err)
	}
	return m, h
}

func request() contract.Request {
	return contract.Request{
		State:     map[string]any{"history": []map[string]string{{"sender": "Alice", "text": "水月你觉得呢"}}},
		Questions: map[string]contract.Question{"wake.a1.m1": {Instructions: "Is the last message addressed to Mizuki?"}},
	}
}

var jev = Config{Steps: []Step{{Provider: "jev", Model: "jev-latest"}}}

// twoSteps asks jev, then gemini.
var twoSteps = Config{Steps: []Step{{Provider: "jev", Model: "jev-latest"}, {Provider: "gemini", Model: "gemini-decision-1"}}}

// The provider is asked with the model of the settings, and its answers
// are the module's.
func TestDecide(t *testing.T) {
	p := &provider{answers: contract.Answers{"wake.a1.m1": 0.92}}
	m, _ := started(t, map[string]*provider{"jev": p}, jev)
	got, err := m.Decide(context.Background(), request())
	if err != nil || got["wake.a1.m1"] != 0.92 || p.model != "jev-latest" {
		t.Errorf("answers %v, %v; model %q", got, err, p.model)
	}
}

// Each request is recorded with its outcome, duration, the asking module,
// the provider, the step, and the model that answered, what was asked
// under the caller's IDs, the IDs it was sent under when the provider
// changed them, and the provider's reply as it came.
func TestRecord(t *testing.T) {
	p := &provider{
		answers: contract.Answers{"wake.a1.m1": 0.92},
		exchange: contract.Exchange{
			Model: "gemini-decision-1", State: json.RawMessage(`{"history":[]}`),
			Questions: map[string]any{"wake.a1.m1": map[string]string{"type": "noul"}}, IDs: map[string]string{"wake.a1.m1": "q0"},
			Usage: contract.Usage{InputTokens: 354}, RequestID: "req-1", Reply: []byte(`{"answers":{"q0":{"noul":0.92}}}`), Status: 200,
		},
	}
	m, h := started(t, map[string]*provider{"jev": p}, jev)
	ctx := otogi.ContextWithWork(context.Background(), otogi.Work{Module: "chat", Origin: "e1", Event: "e1"})
	if _, err := m.Decide(ctx, request()); err != nil {
		t.Fatal(err)
	}
	if len(h.records) != 1 {
		t.Fatalf("records = %+v, want one", h.records)
	}
	r := h.records[0]
	if r.Kind != "decision.completed" || r.Outcome != "ok" || r.Duration <= 0 {
		t.Errorf("record = %s %s %v", r.Kind, r.Outcome, r.Duration)
	}
	b, err := json.Marshal(r.Payload)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"answers":{"wake.a1.m1":0.92},"model":"gemini-decision-1","module":"chat","provider":"jev","question_ids":{"wake.a1.m1":"q0"},"questions":{"wake.a1.m1":{"type":"noul"}},"reply":{"answers":{"q0":{"noul":0.92}}},"request_id":"req-1","state":{"history":[]},"step":1,"usage":{"input_tokens":354,"output_tokens":0}}`
	if string(b) != want {
		t.Errorf("payload =\n%s\nwant\n%s", b, want)
	}
}

// A failure is recorded as decision.failed with the error, the status, and
// a reply that is not JSON as text, and is the module's error.
func TestRecordFailure(t *testing.T) {
	p := &provider{
		exchange: contract.Exchange{Model: "jev-latest", Status: 502, Reply: []byte("Bad Gateway")},
		err:      fmt.Errorf("typesafe jev: HTTP 502: Bad Gateway: %w", otogi.ErrUnavailable),
	}
	m, h := started(t, map[string]*provider{"jev": p}, jev)
	if _, err := m.Decide(context.Background(), request()); !errors.Is(err, otogi.ErrUnavailable) || !strings.Contains(err.Error(), "HTTP 502") {
		t.Errorf("err = %v", err)
	}
	r := h.records[0]
	pl := r.Payload.(map[string]any)
	if r.Kind != "decision.failed" || r.Outcome != "error" || pl["reply"] != "Bad Gateway" || pl["status"] != 502 ||
		!strings.Contains(fmt.Sprint(pl["error"]), "HTTP 502") || pl["provider"] != "jev" || pl["step"] != 1 {
		t.Errorf("record = %s %s %v", r.Kind, r.Outcome, pl)
	}
}

// The timeout bounds each step's request: one that outlasts it is no
// decision. Unset, it is five seconds.
func TestTimeout(t *testing.T) {
	p := &provider{block: true}
	m, _ := started(t, map[string]*provider{"jev": p}, Config{Steps: jev.Steps, Timeout: otogi.Duration(50 * time.Millisecond)})
	if _, err := m.Decide(context.Background(), request()); !errors.Is(err, otogi.ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
	q := &provider{answers: contract.Answers{}}
	m, _ = started(t, map[string]*provider{"jev": q}, jev)
	if _, err := m.Decide(context.Background(), request()); err != nil || q.deadline <= 4*time.Second || q.deadline > 5*time.Second {
		t.Errorf("deadline %v, %v; want five seconds", q.deadline, err)
	}
}

// A step that answers ends the request: the next is not asked.
func TestFirstStepAnswers(t *testing.T) {
	a, b := &provider{answers: contract.Answers{"wake.a1.m1": 0.7}}, &provider{answers: contract.Answers{"wake.a1.m1": 0.1}}
	m, h := started(t, map[string]*provider{"jev": a, "gemini": b}, twoSteps)
	if got, err := m.Decide(context.Background(), request()); err != nil || got["wake.a1.m1"] != 0.7 || b.asked != 0 || len(h.records) != 1 {
		t.Errorf("answers %v, %v; second asked %d times; records %d", got, err, b.asked, len(h.records))
	}
}

// A step that fails, whatever the failure, passes the same request to the
// next, with its model and its own timeout; each step is recorded with its
// number.
func TestNextStepOnFailure(t *testing.T) {
	for name, first := range map[string]*provider{
		"refused":     {err: fmt.Errorf("typesafe jev: HTTP 400: %w", otogi.ErrInvalid)},
		"unavailable": {err: fmt.Errorf("typesafe jev: HTTP 503: %w", otogi.ErrUnavailable)},
		"timed out":   {block: true},
	} {
		t.Run(name, func(t *testing.T) {
			second := &provider{answers: contract.Answers{"wake.a1.m1": 0.4}, exchange: contract.Exchange{Model: "gemini-decision-1"}}
			cfg := Config{Steps: twoSteps.Steps, Timeout: otogi.Duration(50 * time.Millisecond)}
			m, h := started(t, map[string]*provider{"jev": first, "gemini": second}, cfg)
			ctx := otogi.ContextWithWork(context.Background(), otogi.Work{Module: "chat", Origin: "e1", Event: "e1"})
			got, err := m.Decide(ctx, request())
			if err != nil || got["wake.a1.m1"] != 0.4 || second.model != "gemini-decision-1" {
				t.Fatalf("answers %v, %v; second asked for %q", got, err, second.model)
			}
			if second.deadline <= 0 || second.deadline > 50*time.Millisecond {
				t.Errorf("second step's deadline %v, want its own 50ms", second.deadline)
			}
			if len(h.records) != 2 {
				t.Fatalf("records = %+v, want two", h.records)
			}
			for i, want := range []struct{ kind, provider string }{{"decision.failed", "jev"}, {"decision.completed", "gemini"}} {
				pl := h.records[i].Payload.(map[string]any)
				if h.records[i].Kind != want.kind || pl["provider"] != want.provider || pl["step"] != i+1 || fmt.Sprint(pl["module"]) != "chat" {
					t.Errorf("record %d = %s %v", i, h.records[i].Kind, pl)
				}
			}
		})
	}
}

// When every step fails, the error is the last one's, and says so.
func TestEveryStepFails(t *testing.T) {
	a := &provider{err: fmt.Errorf("typesafe jev: HTTP 400: %w", otogi.ErrInvalid)}
	b := &provider{err: fmt.Errorf("gemini: HTTP 503: %w", otogi.ErrUnavailable)}
	m, h := started(t, map[string]*provider{"jev": a, "gemini": b}, twoSteps)
	_, err := m.Decide(context.Background(), request())
	if !errors.Is(err, otogi.ErrUnavailable) || errors.Is(err, otogi.ErrInvalid) || !strings.Contains(err.Error(), "every step failed") || !strings.Contains(err.Error(), "gemini: HTTP 503") {
		t.Errorf("err = %v, want the second step's", err)
	}
	if len(h.records) != 2 || h.records[0].Kind != "decision.failed" || h.records[1].Kind != "decision.failed" {
		t.Errorf("records = %+v", h.records)
	}
}

// Once the caller stops waiting, no later step is asked.
func TestCallerDoneStopsTheSteps(t *testing.T) {
	a, b := &provider{block: true}, &provider{answers: contract.Answers{"wake.a1.m1": 0.4}}
	m, h := started(t, map[string]*provider{"jev": a, "gemini": b}, twoSteps)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := m.Decide(ctx, request())
	if err == nil || strings.Contains(err.Error(), "every step failed") || b.asked != 0 || len(h.records) != 1 {
		t.Errorf("err %v; second asked %d times; records %d", err, b.asked, len(h.records))
	}
}

// A step that answers some of the questions has answered: the rest are no
// decision, and the next step is not asked.
func TestPartialAnswersAreAnAnswer(t *testing.T) {
	a, b := &provider{answers: contract.Answers{}}, &provider{answers: contract.Answers{"wake.a1.m1": 0.4}}
	m, _ := started(t, map[string]*provider{"jev": a, "gemini": b}, twoSteps)
	if got, err := m.Decide(context.Background(), request()); err != nil || len(got) != 0 || b.asked != 0 {
		t.Errorf("answers %v, %v; second asked %d times", got, err, b.asked)
	}
}

// Start provides the service under its name.
func TestService(t *testing.T) {
	m, h := started(t, map[string]*provider{"jev": {answers: contract.Answers{"wake.a1.m1": 0.48}}}, jev)
	if d := m.Descriptor(); d.ID != "decision" || len(d.Provides) != 1 || d.Provides[0] != contract.Service {
		t.Errorf("descriptor = %+v", d)
	}
	d, err := otogi.Lookup[contract.Decider](h, contract.Service)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := d.Decide(context.Background(), request()); err != nil || got["wake.a1.m1"] != 0.48 {
		t.Errorf("Decide = %v, %v", got, err)
	}
}

// The defaults the settings form shows are the defaults New applies.
func TestDefaults(t *testing.T) {
	providers := map[string]*provider{"jev": {}}
	typed := settingstest.WithDefaults(t, jev)
	a, _ := started(t, providers, typed)
	b, _ := started(t, providers, jev)
	if a.timeout != b.timeout || len(a.steps) != len(b.steps) || a.steps[0].Model != b.steps[0].Model {
		t.Errorf("form defaults %v %+v, applied defaults %v %+v", a.timeout, a.steps, b.timeout, b.steps)
	}
}

// At least one step is required, each with a provider and a model, and a
// provider the Models section does not set, or one that makes no
// decisions, stops the module at the step's field.
func TestSettings(t *testing.T) {
	providers := func(name string) (contract.Provider, error) {
		if name == "jev" {
			return &provider{}, nil
		}
		return nil, fmt.Errorf("provider %q makes no decisions: an OpenAI-compatible provider offers language models only", name)
	}
	for _, c := range []struct {
		cfg  Config
		path string
	}{
		{Config{}, "steps"},
		{Config{Steps: []Step{{Model: "jev-latest"}}}, "steps[0].provider"},
		{Config{Steps: []Step{{Provider: "jev"}}}, "steps[0].model"},
		{Config{Steps: []Step{{Provider: "jev", Model: "jev-latest"}, {Provider: "deepseek", Model: "jev-latest"}}}, "steps[1].provider"},
	} {
		_, err := New(c.cfg, providers)
		var se *otogi.SettingError
		if !errors.As(err, &se) || se.Path != c.path || !errors.Is(err, otogi.ErrInvalid) {
			t.Errorf("%+v: %v, want an error at %s", c.cfg, err, c.path)
		}
	}
}
