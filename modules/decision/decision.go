// Package decision provides the decision service, contract.Service: yes/no
// questions about a state, answered with the probability of yes by a
// decision model of a provider the Models section sets, such as TypeSafe's
// Jev. It handles no events. Every request is recorded in full, state,
// questions, answers, and the provider's reply, so a threshold can be tuned
// against what a judgment saw.
package decision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	contract "github.com/TundraWork/Ex-Otogi/pkg/decision"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// Config is the module's settings.
type Config struct {
	Provider string         `json:"provider" minLength:"1" format:"decision-provider" doc:"The provider in Models that makes the decisions, of a kind that offers decision models."`
	Model    string         `json:"model" minLength:"1" format:"decision-model" doc:"Its decision model, such as jev-latest. jev-latest follows TypeSafe's upgrades, so judgments can change with no change here; name a version, such as jev-1.14.0, to keep them. Thresholds are tuned against one model: another model can need other thresholds in the chat module's judge settings."`
	Timeout  otogi.Duration `json:"timeout,omitempty" default:"5s" doc:"The longest one request may take. A request is not retried: a timeout is no decision."`
}

// defaultTimeout is the timeout when none is set.
const defaultTimeout = 5 * time.Second

// Module is the decision module. Once started it is the decision service.
type Module struct {
	name     string // the provider's name in Models
	provider contract.Provider
	model    string
	timeout  time.Duration
	host     otogi.Host
}

// New builds the module with the provider providers finds by the name cfg
// gives. It does no I/O.
func New(cfg Config, providers func(name string) (contract.Provider, error)) (*Module, error) {
	if cfg.Provider == "" {
		return nil, &otogi.SettingError{Path: "provider", Err: errors.New("set the provider that makes the decisions")}
	}
	if cfg.Model == "" {
		return nil, &otogi.SettingError{Path: "model", Err: errors.New("set the decision model")}
	}
	p, err := providers(cfg.Provider)
	if err != nil {
		return nil, &otogi.SettingError{Path: "provider", Err: err}
	}
	timeout := time.Duration(cfg.Timeout)
	if timeout == 0 {
		timeout = defaultTimeout
	}
	return &Module{name: cfg.Provider, provider: p, model: cfg.Model, timeout: timeout}, nil
}

// Descriptor declares the module: it handles no events and provides the
// decision service.
func (*Module) Descriptor() otogi.ModuleDescriptor {
	return otogi.ModuleDescriptor{ID: "decision", Provides: []string{contract.Service}}
}

// Start provides the decision service.
func (m *Module) Start(_ context.Context, host otogi.Host) error {
	m.host = host
	return host.Provide(contract.Service, contract.Decider(m))
}

// Handle is never called: the module subscribes to nothing.
func (*Module) Handle(context.Context, otogi.Event, otogi.Invocation) error { return nil }

// Decide asks the provider and records the request. It does not retry.
func (m *Module) Decide(ctx context.Context, req contract.Request) (contract.Answers, error) {
	start := time.Now()
	asked, cancel := context.WithTimeout(ctx, m.timeout)
	answers, ex, err := m.provider.Decide(asked, m.model, req)
	cancel()
	took := time.Since(start)

	payload := map[string]any{
		"provider":  m.name,
		"model":     ex.Model,
		"questions": ex.Questions,
		"answers":   answers,
		"usage":     ex.Usage,
	}
	if w, ok := otogi.WorkFrom(ctx); ok {
		payload["module"] = w.Module
	}
	if ex.State != nil {
		payload["state"] = ex.State
	}
	if ex.IDs != nil {
		payload["question_ids"] = ex.IDs
	}
	if ex.RequestID != "" {
		payload["request_id"] = ex.RequestID
	}
	if ex.Reply != nil {
		if json.Valid(ex.Reply) {
			payload["reply"] = json.RawMessage(ex.Reply)
		} else {
			payload["reply"] = string(ex.Reply)
		}
	}
	r := otogi.Record{Kind: "decision.completed", Outcome: "ok", Duration: took, Payload: payload}
	log := m.host.Logger()
	if err != nil {
		r.Kind, r.Outcome = "decision.failed", "error"
		payload["error"] = err.Error()
		if ex.Status != 0 {
			payload["status"] = ex.Status
		}
		log.WarnContext(ctx, "decision: request failed", "provider", m.name, "model", ex.Model, "duration", took, "error", err)
	} else {
		log.DebugContext(ctx, "decision: answered", "provider", m.name, "model", ex.Model, "duration", took, "questions", len(req.Questions), "input_tokens", ex.Usage.InputTokens)
	}
	m.host.Record(ctx, r)
	if err != nil {
		return nil, fmt.Errorf("decision: %w", err)
	}
	return answers, nil
}
