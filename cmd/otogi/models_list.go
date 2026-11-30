package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/TundraWork/Ex-Otogi/internal/adapter/management"
	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// The models of each provider in Models, as last fetched when an operator
// asked, are kept in the module store under the models section, one key per
// provider: its language models and its decision models, which the panel
// offers for the settings that name a model. They are fetched only when
// asked, never on a timer or at start, and a provider removed from the
// section, or renamed, loses its lists.

// modelsKey starts the key of a provider's lists.
const modelsKey = "models/"

// modelList is a provider's models as last fetched. A list saved before
// providers made decisions has no decision models.
type modelList struct {
	At             time.Time   `json:"at"`
	By             string      `json:"by"`
	Models         []llm.Model `json:"models"`
	DecisionModels []llm.Model `json:"decision_models,omitempty"`
}

func (a systemAPI) Providers(ctx context.Context) ([]management.ModelProvider, error) {
	out := []management.ModelProvider{}
	kinds := a.settings.system.models.Load().kinds
	for _, name := range slices.Sorted(maps.Keys(kinds)) {
		p, err := a.settings.savedModels(ctx, name, kinds[name])
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func (a systemAPI) FetchModels(ctx context.Context, name, by string) (management.ModelProvider, error) {
	return a.settings.fetchModels(ctx, name, by)
}

// providerOf is a provider by name, as the API shows it, without models.
func providerOf(name, kind string) management.ModelProvider {
	return management.ModelProvider{Name: name, Kind: kind, Uses: uses(kind), Models: []llm.Model{}, DecisionModels: []llm.Model{}}
}

// withList is p with the lists of saved.
func withList(p management.ModelProvider, saved modelList) management.ModelProvider {
	p.FetchedAt, p.FetchedBy = saved.At, saved.By
	if saved.Models != nil {
		p.Models = saved.Models
	}
	if saved.DecisionModels != nil {
		p.DecisionModels = saved.DecisionModels
	}
	return p
}

// savedModels is the provider named name, of kind, with the lists last
// fetched from it, if any.
func (s *moduleSettings) savedModels(ctx context.Context, name, kind string) (management.ModelProvider, error) {
	out := providerOf(name, kind)
	data, ok, err := s.store.Store(modelsSection).Get(ctx, modelsKey+name)
	if err != nil || !ok {
		return out, err
	}
	var saved modelList
	if err := json.Unmarshal(data, &saved); err != nil {
		return out, fmt.Errorf("the saved models of %s: %w", name, err)
	}
	return withList(out, saved), nil
}

// fetchModels asks a provider for every list it offers, records the fetch,
// and saves the lists in place of the last ones. A failed fetch, of either
// list, leaves the last lists.
func (s *moduleSettings) fetchModels(ctx context.Context, name, by string) (management.ModelProvider, error) {
	ps := s.system.models.Load()
	kind, ok := ps.kinds[name]
	if !ok {
		return management.ModelProvider{}, fmt.Errorf("provider %q is not among the providers set in Models: %w", name, management.ErrNotFound)
	}
	lister, lists := ps.llm[name].(llm.ModelLister)
	decider, decides := ps.decision[name]
	if !lists && !decides {
		return management.ModelProvider{}, fmt.Errorf("provider %q cannot list its models: %w", name, otogi.ErrUnsupported)
	}
	started := time.Now()
	saved := modelList{By: by}
	var err error
	if lists {
		saved.Models, err = lister.ListModels(ctx)
	}
	if err == nil && decides {
		saved.DecisionModels, err = decider.ListDecisionModels(ctx)
	}
	s.modelsFetched(ctx, name, by, started, saved, err)
	if err != nil {
		return management.ModelProvider{}, &management.UpstreamError{Err: err}
	}
	saved.At = time.Now()
	data, err := json.Marshal(saved)
	if err != nil {
		return management.ModelProvider{}, fmt.Errorf("encode the models of %s: %w", name, err)
	}
	// A save of the section that removed the provider meanwhile has
	// deleted its lists: ones fetched before must not come back.
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.system.models.Load().kinds[name]; !ok {
		return management.ModelProvider{}, fmt.Errorf("provider %q was removed while its models were fetched: %w", name, management.ErrNotFound)
	}
	if err := s.store.Store(modelsSection).Put(ctx, modelsKey+name, data); err != nil {
		return management.ModelProvider{}, err
	}
	return withList(providerOf(name, kind), saved), nil
}

// modelsFetched logs and records a fetch of a provider's models: the lists,
// or the failure with the HTTP status the provider answered. The record's
// component is llm:<name>, for a provider of decision models too.
func (s *moduleSettings) modelsFetched(ctx context.Context, name, by string, started time.Time, saved modelList, err error) {
	took := time.Since(started)
	payload := map[string]any{"provider": name, "by": by}
	outcome := "ok"
	if err != nil {
		outcome, payload["error"] = "error", err.Error()
		s.log.Warn("models: fetch failed", "provider", name, "by", by, "took", took.Round(time.Millisecond).String(), "error", err)
	} else {
		if saved.Models != nil {
			payload["models"] = saved.Models
		}
		if saved.DecisionModels != nil {
			payload["decision_models"] = saved.DecisionModels
		}
		s.log.Info("models: fetched", "provider", name, "by", by, "took", took.Round(time.Millisecond).String(), "models", len(saved.Models), "decision_models", len(saved.DecisionModels))
	}
	s.recorder.Record(ctx, otogi.Record{
		At: time.Now(), Kind: "llm.models", Component: "llm:" + name, Outcome: outcome, Duration: took, Payload: payload,
	})
}

// forgetModels deletes the lists of the providers the models section no
// longer sets, once a save has applied it. A failure is logged: the next
// save that leaves the provider out deletes its lists.
func (s *moduleSettings) forgetModels(ctx context.Context) {
	store := s.store.Store(modelsSection)
	keys, err := store.List(ctx, modelsKey)
	if err != nil {
		s.log.Error("models: list the saved lists", "error", err)
		return
	}
	kinds := s.system.models.Load().kinds
	for _, key := range keys {
		if _, ok := kinds[strings.TrimPrefix(key, modelsKey)]; ok {
			continue
		}
		if err := store.Delete(ctx, key); err != nil {
			s.log.Error("models: delete the lists of a provider removed", "key", key, "error", err)
		}
	}
}
