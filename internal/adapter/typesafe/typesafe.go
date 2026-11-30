// Package typesafe is TypeSafe's decision models, such as Jev, as a
// decision.Provider: one request per decision, yes/no questions about a
// state answered with calibrated probabilities.
package typesafe

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/TundraWork/Ex-Otogi/pkg/decision"
	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// DefaultBaseURL is the API's root: decisions go to <root>/systemone, the
// model list comes from <root>/models.
const DefaultBaseURL = "https://api.typesafe.ai/v1"

// maxReply bounds how much of a reply is read.
const maxReply = 1 << 20

// Config configures a Provider.
type Config struct {
	// Name is the provider's name in the Models section, which errors start
	// with.
	Name string
	// APIKey authenticates requests.
	APIKey string
	// BaseURL is the API's root; empty means DefaultBaseURL.
	BaseURL string
}

// Provider is decision.Provider for TypeSafe. It is safe for concurrent use.
type Provider struct {
	label string // how errors start: "typesafe <name>"
	base  string
	key   string
	http  *http.Client
}

var _ decision.Provider = (*Provider)(nil)

// New builds a provider. It does no I/O.
func New(cfg Config) (*Provider, error) {
	if cfg.APIKey == "" {
		return nil, errors.New("typesafe: no API key")
	}
	return &Provider{label: "typesafe " + cfg.Name, base: strings.TrimRight(cmp.Or(cfg.BaseURL, DefaultBaseURL), "/"), key: cfg.APIKey, http: &http.Client{}}, nil
}

// request is the body of a decision request.
type request struct {
	Model     string              `json:"model"`
	State     json.RawMessage     `json:"state"`
	Questions map[string]question `json:"questions"`
}

// question is a yes/no question ("noul").
type question struct {
	Type         string    `json:"type"`
	Instructions string    `json:"instructions"`
	Criteria     *criteria `json:"criteria,omitempty"`
}

// criteria says what counts as yes and as no.
type criteria struct {
	True  string `json:"true"`
	False string `json:"false"`
}

// reply is the body of an answer.
type reply struct {
	Model   string            `json:"model"`
	Answers map[string]answer `json:"answers"`
	Usage   decision.Usage    `json:"usage"`
}

// answer is one question's answer; Noul is the probability of yes.
type answer struct {
	Type string   `json:"type"`
	Noul *float64 `json:"noul"`
}

// failure is the body of an error.
type failure struct {
	Detail struct {
		Message string `json:"message"`
	} `json:"detail"`
}

// Decide sends req to model. It does not retry; the caller's context bounds
// it.
func (p *Provider) Decide(ctx context.Context, model string, req decision.Request) (decision.Answers, decision.Exchange, error) {
	ex := decision.Exchange{Model: model}
	state, err := json.Marshal(req.State)
	if err != nil {
		return nil, ex, fmt.Errorf("%s: state: %w: %w", p.label, err, otogi.ErrInvalid)
	}
	ex.State = state
	questions := make(map[string]question, len(req.Questions))
	for id, q := range req.Questions {
		tq := question{Type: "noul", Instructions: q.Instructions}
		if q.Criteria != nil {
			tq.Criteria = &criteria{True: q.Criteria.True, False: q.Criteria.False}
		}
		questions[id] = tq
	}
	ex.Questions = questions
	body, err := json.Marshal(request{Model: model, State: state, Questions: questions})
	if err != nil {
		return nil, ex, fmt.Errorf("%s: request: %w: %w", p.label, err, otogi.ErrInvalid)
	}
	status, header, data, err := p.do(ctx, http.MethodPost, "/systemone", body)
	ex.Status, ex.Reply = status, data
	if header != nil {
		ex.RequestID = header.Get("x-typesafe-request-id")
	}
	if err != nil {
		return nil, ex, err
	}
	var r reply
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, ex, fmt.Errorf("%s: reply: %w: %w", p.label, err, otogi.ErrUnavailable)
	}
	if r.Answers == nil {
		return nil, ex, fmt.Errorf("%s: reply has no answers: %w", p.label, otogi.ErrUnavailable)
	}
	ex.Model = cmp.Or(r.Model, model)
	ex.Usage = r.Usage
	answers := make(decision.Answers, len(r.Answers))
	for id, a := range r.Answers {
		if a.Noul != nil {
			answers[id] = *a.Noul
		}
	}
	return answers, ex, nil
}

// ListDecisionModels lists the models GET <base>/models gives, by name.
func (p *Provider) ListDecisionModels(ctx context.Context) ([]llm.Model, error) {
	_, _, data, err := p.do(ctx, http.MethodGet, "/models", nil)
	if err != nil {
		return nil, err
	}
	var list struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("%s: model list: %w: %w", p.label, err, otogi.ErrUnavailable)
	}
	out := []llm.Model{}
	for _, m := range list.Models {
		if m.Name != "" {
			out = append(out, llm.Model{ID: m.Name})
		}
	}
	return out, nil
}

// do sends one request with the key and reads the reply. A failing status
// is an llm.HTTPError: a rate limit or an outage is unavailable, any other
// refusal is the request's.
func (p *Provider) do(ctx context.Context, method, path string, body []byte) (int, http.Header, []byte, error) {
	var in io.Reader
	if body != nil {
		in = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base+path, in)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%s: request: %w: %w", p.label, err, otogi.ErrInvalid)
	}
	req.Header.Set("Authorization", "Bearer "+p.key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%s: %w: %w", p.label, err, otogi.ErrUnavailable)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReply))
	if err != nil {
		return resp.StatusCode, resp.Header, data, fmt.Errorf("%s: read reply: %w: %w", p.label, err, otogi.ErrUnavailable)
	}
	if resp.StatusCode == http.StatusOK {
		return resp.StatusCode, resp.Header, data, nil
	}
	e := &llm.HTTPError{Provider: p.label, Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode), Kind: otogi.ErrInvalid}
	var f failure
	if json.Unmarshal(data, &f) == nil && f.Detail.Message != "" {
		e.Message = f.Detail.Message
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		e.Kind = otogi.ErrUnavailable
	}
	return resp.StatusCode, resp.Header, data, e
}
