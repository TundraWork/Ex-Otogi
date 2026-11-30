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

	model    string
	deadline time.Duration
}

func (p *provider) Decide(ctx context.Context, model string, _ contract.Request) (contract.Answers, contract.Exchange, error) {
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

// started returns a started module asking p as the provider jev, and its
// host.
func started(t *testing.T, p *provider, cfg Config) (*Module, *host) {
	t.Helper()
	m, err := New(cfg, func(name string) (contract.Provider, error) {
		if name != "jev" {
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

var jev = Config{Provider: "jev", Model: "jev-latest"}

// The provider is asked with the model of the settings, and its answers
// are the module's.
func TestDecide(t *testing.T) {
	p := &provider{answers: contract.Answers{"wake.a1.m1": 0.92}}
	m, _ := started(t, p, jev)
	got, err := m.Decide(context.Background(), request())
	if err != nil || got["wake.a1.m1"] != 0.92 || p.model != "jev-latest" {
		t.Errorf("answers %v, %v; model %q", got, err, p.model)
	}
}

// Each request is recorded with its outcome, duration, the asking module,
// the provider and the model that answered, what was asked under the
// caller's IDs, the IDs it was sent under when the provider changed them,
// and the provider's reply as it came.
func TestRecord(t *testing.T) {
	p := &provider{
		answers: contract.Answers{"wake.a1.m1": 0.92},
		exchange: contract.Exchange{
			Model: "gemini-decision-1", State: json.RawMessage(`{"history":[]}`),
			Questions: map[string]any{"wake.a1.m1": map[string]string{"type": "noul"}}, IDs: map[string]string{"wake.a1.m1": "q0"},
			Usage: contract.Usage{InputTokens: 354}, RequestID: "req-1", Reply: []byte(`{"answers":{"q0":{"noul":0.92}}}`), Status: 200,
		},
	}
	m, h := started(t, p, jev)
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
	want := `{"answers":{"wake.a1.m1":0.92},"model":"gemini-decision-1","module":"chat","provider":"jev","question_ids":{"wake.a1.m1":"q0"},"questions":{"wake.a1.m1":{"type":"noul"}},"reply":{"answers":{"q0":{"noul":0.92}}},"request_id":"req-1","state":{"history":[]},"usage":{"input_tokens":354,"output_tokens":0}}`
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
	m, h := started(t, p, jev)
	if _, err := m.Decide(context.Background(), request()); !errors.Is(err, otogi.ErrUnavailable) || !strings.Contains(err.Error(), "HTTP 502") {
		t.Errorf("err = %v", err)
	}
	r := h.records[0]
	pl := r.Payload.(map[string]any)
	if r.Kind != "decision.failed" || r.Outcome != "error" || pl["reply"] != "Bad Gateway" || pl["status"] != 502 ||
		!strings.Contains(fmt.Sprint(pl["error"]), "HTTP 502") || pl["provider"] != "jev" {
		t.Errorf("record = %s %s %v", r.Kind, r.Outcome, pl)
	}
}

// The timeout bounds the provider's request: one that outlasts it is no
// decision. Unset, it is five seconds.
func TestTimeout(t *testing.T) {
	p := &provider{block: true}
	m, _ := started(t, p, Config{Provider: "jev", Model: "jev-latest", Timeout: otogi.Duration(50 * time.Millisecond)})
	if _, err := m.Decide(context.Background(), request()); !errors.Is(err, otogi.ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
	q := &provider{answers: contract.Answers{}}
	m, _ = started(t, q, jev)
	if _, err := m.Decide(context.Background(), request()); err != nil || q.deadline <= 4*time.Second || q.deadline > 5*time.Second {
		t.Errorf("deadline %v, %v; want five seconds", q.deadline, err)
	}
}

// Start provides the service under its name.
func TestService(t *testing.T) {
	m, h := started(t, &provider{answers: contract.Answers{"wake.a1.m1": 0.48}}, jev)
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
	typed := settingstest.WithDefaults(t, jev)
	a, _ := started(t, &provider{}, typed)
	b, _ := started(t, &provider{}, jev)
	if a.timeout != b.timeout || a.model != b.model {
		t.Errorf("form defaults %v %s, applied defaults %v %s", a.timeout, a.model, b.timeout, b.model)
	}
}

// The provider and the model are required, and a provider the Models
// section does not set, or one that makes no decisions, stops the module
// at the field.
func TestSettings(t *testing.T) {
	providers := func(name string) (contract.Provider, error) {
		return nil, fmt.Errorf("provider %q makes no decisions: an OpenAI-compatible provider offers language models only", name)
	}
	for _, c := range []struct {
		cfg  Config
		path string
	}{
		{Config{Model: "jev-latest"}, "provider"},
		{Config{Provider: "jev"}, "model"},
		{Config{Provider: "deepseek", Model: "jev-latest"}, "provider"},
	} {
		_, err := New(c.cfg, providers)
		var se *otogi.SettingError
		if !errors.As(err, &se) || se.Path != c.path || !errors.Is(err, otogi.ErrInvalid) {
			t.Errorf("%+v: %v, want an error at %s", c.cfg, err, c.path)
		}
	}
}
