package typesafe

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/TundraWork/Ex-Otogi/pkg/decision"
)

// TestLiveTypeSafe calls the real TypeSafe API. It runs only when
// OTOGI_TYPESAFE_API_KEY is set, so it is not part of make quality:
//
//	OTOGI_TYPESAFE_API_KEY=... go test -run Live -v ./internal/adapter/typesafe
func TestLiveTypeSafe(t *testing.T) {
	key := os.Getenv("OTOGI_TYPESAFE_API_KEY")
	if key == "" {
		t.Skip("OTOGI_TYPESAFE_API_KEY is not set")
	}
	p, err := New(Config{Name: "typesafe", APIKey: key})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	got, ex, err := p.Decide(ctx, "jev-latest", decision.Request{
		State: map[string]any{"history": []map[string]string{
			{"sender": "Alice", "text": "Mizuki, what do you think of this song?"},
		}},
		Questions: map[string]decision.Question{
			"to_mizuki": {Instructions: "Is the last message in history addressed to Mizuki?"},
			"weather":   {Instructions: "Is the last message in history about the weather?"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("answers %v, model %s, usage %+v", got, ex.Model, ex.Usage)
	if got["to_mizuki"] <= 0.5 || got["weather"] >= 0.5 || ex.Usage.InputTokens <= 0 {
		t.Errorf("answers = %v, usage %+v; want to_mizuki above 0.5, weather below, and input tokens", got, ex.Usage)
	}
	models, err := p.ListDecisionModels(ctx)
	if err != nil || len(models) == 0 {
		t.Fatalf("models %v, %v", models, err)
	}
	t.Logf("models %v", models)
}
