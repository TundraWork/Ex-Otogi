// Package decision is the contract between modules and the decision
// service: yes/no questions about a state, answered with calibrated
// probabilities. The decision module provides it as Service; a module that
// asks lists Service in its descriptor's Requires and looks it up with
// otogi.Lookup[Decider]. The decision module asks a Provider, one the
// Models section sets, such as TypeSafe's Jev.
package decision

import (
	"context"
	"encoding/json"

	"github.com/TundraWork/Ex-Otogi/pkg/llm"
)

// Service is the name the decision service is provided under.
const Service = "decision"

// Decider answers yes/no questions about a state. It is safe for concurrent
// use and records every request in the event log.
type Decider interface {
	// Decide sends one request. Errors wrap otogi.ErrInvalid when the
	// request is malformed or rejected, and otogi.ErrUnavailable for
	// timeouts, rate limits, and outages; it does not retry. Callers treat
	// an error as "no decision", never as "no".
	Decide(ctx context.Context, req Request) (Answers, error)
}

// Request is the state and the questions asked about it.
type Request struct {
	// State is sent as JSON; questions refer to its fields.
	State any
	// Questions are keyed by IDs the caller chooses; at least one.
	Questions map[string]Question
}

// Question is a yes/no question.
type Question struct {
	// Instructions is the whole question, as text. It names what in the
	// state it is about, such as which message to judge.
	Instructions string
	// Criteria, if set, says what counts as yes and as no.
	Criteria *Criteria
}

// Criteria describes the two answers.
type Criteria struct {
	True  string
	False string
}

// Answers maps question IDs to the probability that the answer is yes. A
// question the service did not answer is missing.
type Answers map[string]float64

// Provider is a service that answers requests with the decision models it
// offers. The decision module asks one; other modules ask the module.
type Provider interface {
	// Decide sends one request to model. Errors wrap otogi.ErrInvalid or
	// otogi.ErrUnavailable as Decider's do; it does not retry. The
	// exchange is what was sent and received, for the record, on error as
	// on success, as far as the request got.
	Decide(ctx context.Context, model string, req Request) (Answers, Exchange, error)
	// ListDecisionModels lists the decision models the provider offers.
	ListDecisionModels(ctx context.Context) ([]llm.Model, error)
}

// Exchange is what a Provider sent and received, for the record.
type Exchange struct {
	// Model is the model that answered, as the provider names it (Jev
	// answers jev-latest with its version, such as jev-1.14.0), else the
	// one asked for.
	Model string
	// State is the state as sent.
	State json.RawMessage
	// Questions are the questions as sent, in the provider's shape, keyed
	// by the caller's IDs.
	Questions any
	// IDs is the ID each question was sent under, by the caller's ID; nil
	// when they were sent as they are.
	IDs map[string]string
	// Usage is what the request used, as the provider reports it.
	Usage Usage
	// RequestID is the provider's ID of the request, when it gives one.
	RequestID string
	// Reply is the provider's reply as it came, on success and on error.
	Reply []byte
	// Status is the HTTP status the provider answered.
	Status int
}

// Usage is what a request used.
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}
