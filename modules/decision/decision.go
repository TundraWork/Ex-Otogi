// Package decision provides the decision service, contract.Service: yes/no
// questions about a state, answered with the probability of yes by decision
// models of providers the Models section sets, such as TypeSafe's Jev,
// tried in order. It handles no events. Every request is recorded in full,
// state, questions, answers, and the provider's reply, so a threshold can be
// tuned against what a judgment saw.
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
	Steps   []Step         `json:"steps" minItems:"1" ordered:"true" doc:"The decision models, tried in order: when one fails (it times out, refuses the request, or its service is down or out of quota), the next is asked the same questions. Thresholds are tuned against one model: a later step answers on the same thresholds in the chat module's judge settings, and may judge differently."`
	Timeout otogi.Duration `json:"timeout,omitempty" default:"5s" doc:"The longest one step's request may take. A step is not retried: when it times out, the next step is asked."`
}

// Step is one decision model.
type Step struct {
	Provider string `json:"provider" minLength:"1" format:"decision-provider" doc:"The provider in Models that makes the decisions, of a kind that offers decision models."`
	Model    string `json:"model" minLength:"1" format:"decision-model" doc:"Its decision model, such as jev-latest or gemini-decision-1. jev-latest follows TypeSafe's upgrades, so judgments can change with no change here; name a version, such as jev-1.14.0, to keep them."`
}

// defaultTimeout is the timeout when none is set.
const defaultTimeout = 5 * time.Second

// step is a Step with its provider found.
type step struct {
	Step
	provider contract.Provider
}

// Module is the decision module. Once started it is the decision service.
type Module struct {
	steps   []step
	timeout time.Duration
	host    otogi.Host
}

// New builds the module with the providers providers finds by the names
// the steps give. It does no I/O.
func New(cfg Config, providers func(name string) (contract.Provider, error)) (*Module, error) {
	if len(cfg.Steps) == 0 {
		return nil, &otogi.SettingError{Path: "steps", Err: errors.New("set at least one decision model")}
	}
	steps := make([]step, len(cfg.Steps))
	var errs []error
	for i, s := range cfg.Steps {
		at := fmt.Sprintf("steps[%d]", i)
		if s.Model == "" {
			errs = append(errs, &otogi.SettingError{Path: at + ".model", Err: errors.New("set the decision model")})
		}
		if s.Provider == "" {
			errs = append(errs, &otogi.SettingError{Path: at + ".provider", Err: errors.New("set the provider that makes the decisions")})
			continue
		}
		p, err := providers(s.Provider)
		if err != nil {
			errs = append(errs, &otogi.SettingError{Path: at + ".provider", Err: err})
		}
		steps[i] = step{Step: s, provider: p}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	timeout := time.Duration(cfg.Timeout)
	if timeout == 0 {
		timeout = defaultTimeout
	}
	return &Module{steps: steps, timeout: timeout}, nil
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

// Decide asks the steps in order until one answers, and records each
// request. A step is not retried: one that fails passes the request to the
// next, unless ctx has ended. When none answers, the error is the last
// one's.
func (m *Module) Decide(ctx context.Context, req contract.Request) (contract.Answers, error) {
	var err error
	asked := 0
	for i, s := range m.steps {
		if i > 0 && ctx.Err() != nil {
			break // the caller stopped waiting
		}
		asked++
		var answers contract.Answers
		if answers, err = m.ask(ctx, i+1, s, req); err == nil {
			return answers, nil
		}
	}
	if asked > 1 && asked == len(m.steps) {
		return nil, fmt.Errorf("decision: every step failed: %w", err)
	}
	return nil, fmt.Errorf("decision: %w", err)
}

// ask sends the request to one step, the nth, within the timeout, and
// records it.
func (m *Module) ask(ctx context.Context, n int, s step, req contract.Request) (contract.Answers, error) {
	start := time.Now()
	asked, cancel := context.WithTimeout(ctx, m.timeout)
	answers, ex, err := s.provider.Decide(asked, s.Model, req)
	cancel()
	took := time.Since(start)

	payload := map[string]any{
		"provider":  s.Provider,
		"step":      n,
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
		log.WarnContext(ctx, "decision: request failed", "step", n, "provider", s.Provider, "model", s.Model, "duration", took, "error", err)
	} else {
		log.DebugContext(ctx, "decision: answered", "step", n, "provider", s.Provider, "model", ex.Model, "duration", took, "questions", len(req.Questions), "input_tokens", ex.Usage.InputTokens)
	}
	m.host.Record(ctx, r)
	return answers, err
}
