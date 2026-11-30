package gemini

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/TundraWork/Ex-Otogi/pkg/decision"
	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

var _ decision.Provider = (*Provider)(nil)

// The Gemini API's endpoint and version when the settings name none, as the
// SDK has them.
const (
	defaultBase    = "https://generativelanguage.googleapis.com"
	defaultVersion = "v1beta"
)

// maxDecisionReply bounds how much of a decision reply is read.
const maxDecisionReply = 1 << 20

// decisionsURL is where decision requests go for an endpoint as Config
// takes it: its base, its version or the SDK's default, and /decisions.
func decisionsURL(endpoint string) string {
	base, version := splitVersion(endpoint)
	return strings.TrimSuffix(cmp.Or(base, defaultBase), "/") + "/" + cmp.Or(version, defaultVersion) + "/decisions"
}

// decisionRequest is the body of a decision request.
type decisionRequest struct {
	Model     string                      `json:"model"`
	Input     string                      `json:"input"`
	Questions map[string]decisionQuestion `json:"questions"`
}

// decisionQuestion is a yes/no question ("noul").
type decisionQuestion struct {
	Type         string            `json:"type"`
	Instructions string            `json:"instructions"`
	Criteria     *decisionCriteria `json:"criteria,omitempty"`
}

// decisionCriteria says what counts as yes and as no.
type decisionCriteria struct {
	True  string `json:"true_description,omitempty"`
	False string `json:"false_description,omitempty"`
}

// decisionReply is the body of an answer.
type decisionReply struct {
	Answers map[string]struct {
		Noul *float64 `json:"noul"`
	} `json:"answers"`
	Usage struct {
		Input  int `json:"total_input_tokens"`
		Output int `json:"total_output_tokens"`
	} `json:"usage"`
	PromptFeedback *struct {
		BlockReason string `json:"block_reason"`
	} `json:"prompt_feedback"`
}

// decisionFailure is the body of an error.
type decisionFailure struct {
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Decide sends req to model, a decision model such as gemini-decision-1;
// see decision.Provider. The state goes as JSON text, and the questions
// under the IDs q0, q1, … in the order of the caller's, which Gemini's
// pattern ([A-Za-z0-9_-]) may refuse; the answers come back under the
// caller's. It does not retry.
func (p *Provider) Decide(ctx context.Context, model string, req decision.Request) (decision.Answers, decision.Exchange, error) {
	label := "gemini " + p.name
	ex := decision.Exchange{Model: model}
	state, err := jsonText(req.State)
	if err != nil {
		return nil, ex, fmt.Errorf("%s: state: %w: %w", label, err, otogi.ErrInvalid)
	}
	ex.State = state
	ids := slices.Sorted(maps.Keys(req.Questions))
	sent := make(map[string]decisionQuestion, len(ids))
	asked := make(map[string]decisionQuestion, len(ids))
	ex.IDs = make(map[string]string, len(ids))
	caller := make(map[string]string, len(ids))
	for i, id := range ids {
		q := req.Questions[id]
		g := decisionQuestion{Type: "noul", Instructions: q.Instructions}
		if q.Criteria != nil {
			g.Criteria = &decisionCriteria{True: q.Criteria.True, False: q.Criteria.False}
		}
		sentID := "q" + strconv.Itoa(i)
		sent[sentID], asked[id], ex.IDs[id], caller[sentID] = g, g, sentID, id
	}
	ex.Questions = asked
	body, err := json.Marshal(decisionRequest{Model: model, Input: string(state), Questions: sent})
	if err != nil {
		return nil, ex, fmt.Errorf("%s: request: %w: %w", label, err, otogi.ErrInvalid)
	}
	ex.Status, ex.Reply, err = p.postDecision(ctx, label, body)
	if err != nil {
		return nil, ex, err
	}
	var r decisionReply
	if err := json.Unmarshal(ex.Reply, &r); err != nil {
		return nil, ex, fmt.Errorf("%s: reply: %w: %w", label, err, otogi.ErrUnavailable)
	}
	ex.Usage = decision.Usage{InputTokens: r.Usage.Input, OutputTokens: r.Usage.Output}
	if len(r.Answers) == 0 {
		if r.PromptFeedback != nil && r.PromptFeedback.BlockReason != "" {
			return nil, ex, fmt.Errorf("%s: blocked: %s: %w", label, r.PromptFeedback.BlockReason, otogi.ErrUnavailable)
		}
		return nil, ex, fmt.Errorf("%s: reply has no answers: %w", label, otogi.ErrUnavailable)
	}
	answers := make(decision.Answers, len(r.Answers))
	for sentID, a := range r.Answers {
		if id, ok := caller[sentID]; ok && a.Noul != nil {
			answers[id] = *a.Noul
		}
	}
	return answers, ex, nil
}

// jsonText is v as JSON text for a model to read: characters such as < and
// & as they are, not escaped for HTML.
func jsonText(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// postDecision sends one decision request with the key and reads the reply.
// A failing status is an llm.HTTPError: a rate limit or an outage is
// unavailable, any other refusal is the request's.
func (p *Provider) postDecision(ctx context.Context, label string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.decisions, bytes.NewReader(body))
	if err != nil {
		return 0, nil, fmt.Errorf("%s: request: %w: %w", label, err, otogi.ErrInvalid)
	}
	req.Header.Set("x-goog-api-key", p.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.http.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%s: %w: %w", label, err, otogi.ErrUnavailable)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxDecisionReply))
	if err != nil {
		return resp.StatusCode, data, fmt.Errorf("%s: read reply: %w: %w", label, err, otogi.ErrUnavailable)
	}
	if resp.StatusCode == http.StatusOK {
		return resp.StatusCode, data, nil
	}
	e := &llm.HTTPError{Provider: label, Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode), Kind: otogi.ErrInvalid}
	var f decisionFailure
	if json.Unmarshal(data, &f) == nil && f.Error.Message != "" {
		e.Message = strings.TrimSpace(f.Error.Message)
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		e.Kind = otogi.ErrUnavailable
	}
	return resp.StatusCode, data, e
}

// ListDecisionModels lists the models that make decisions (createDecision),
// every page of GET models; see decision.Provider. A decision model writes
// nothing, so only its input limit is kept.
func (p *Provider) ListDecisionModels(ctx context.Context) ([]llm.Model, error) {
	models, err := p.listModels(ctx, "createDecision")
	for i := range models {
		models[i].OutputTokens = 0
	}
	return models, err
}
