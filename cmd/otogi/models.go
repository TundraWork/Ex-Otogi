package main

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"regexp"
	"slices"

	"github.com/TundraWork/Ex-Otogi/internal/adapter/gemini"
	"github.com/TundraWork/Ex-Otogi/internal/adapter/openai"
	"github.com/TundraWork/Ex-Otogi/internal/adapter/typesafe"
	contract "github.com/TundraWork/Ex-Otogi/pkg/decision"
	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// modelsSettings is the providers modules can use, the system:models
// section, each under the name a module uses it by: a name is of one
// provider, of one kind. Gemini providers offer language models and
// decision models, OpenAI-compatible ones language models, and TypeSafe
// decision models.
type modelsSettings struct {
	Gemini   map[string]geminiSettings   `json:"gemini,omitempty" doc:"Google Gemini, each under the provider name modules use: lowercase letters, digits, - and _. Its language models answer agents and describe media, and its decision models, such as gemini-decision-1, can be steps of Decisions. One key each: a free-tier key and a paid one are two providers, which media's steps can try in turn. Google may use what the free tier is sent to improve its products: see Language model data in docs/security.md."`
	OpenAI   map[string]openAISettings   `json:"openai,omitempty" doc:"Services that speak the OpenAI Chat Completions API, such as DeepSeek, each under the provider name modules use: lowercase letters, digits, - and _. Their language models answer agents."`
	TypeSafe map[string]typeSafeSettings `json:"typesafe,omitempty" doc:"TypeSafe, whose decision models, such as Jev, answer the yes/no questions of the decision service, each under the provider name Decisions uses: lowercase letters, digits, - and _."`
}

type geminiSettings struct {
	APIKey  otogi.Secret `json:"api_key" doc:"The Gemini API key."`
	BaseURL string       `json:"base_url,omitempty" default:"https://generativelanguage.googleapis.com/v1beta" doc:"The API endpoint, with or without its version. A proxy or gateway that speaks the Gemini Interactions API works too; decisions go to <base>/<version>/decisions, so for its decision models the gateway must pass that path as well, or the step fails and Decisions asks the next."`
}

type openAISettings struct {
	BaseURL string       `json:"base_url" doc:"The API's base, without /chat/completions, for example https://api.deepseek.com or https://api.openai.com/v1."`
	APIKey  otogi.Secret `json:"api_key" doc:"The key that authenticates requests."`
}

type typeSafeSettings struct {
	APIKey  otogi.Secret `json:"api_key" doc:"The TypeSafe API key."`
	BaseURL string       `json:"base_url,omitempty" default:"https://api.typesafe.ai/v1" doc:"The API's root: decisions go to <base_url>/systemone, the model list comes from <base_url>/models."`
}

// Provider kinds, as the API names them.
const (
	kindGemini   = "gemini"
	kindOpenAI   = "openai"
	kindTypeSafe = "typesafe"
)

// providers is what the Models section builds: the providers of language
// models and of decisions, by name, and each name's kind.
type providers struct {
	llm      map[string]llm.Provider
	decision map[string]contract.Provider
	kinds    map[string]string
}

// uses is what a provider of kind offers: "language", "decision", or both.
func uses(kind string) []string {
	switch kind {
	case kindGemini:
		return []string{"language", "decision"}
	case kindTypeSafe:
		return []string{"decision"}
	default:
		return []string{"language"}
	}
}

// providerName is what a provider may be called.
var providerName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// validate checks what the schema cannot say: the names, which no two
// providers share, and the addresses.
func (c modelsSettings) validate() []error {
	var errs []error
	badName := errors.New("want a name of lowercase letters, digits, - and _")
	taken := map[string]string{}
	check := func(kind, name, base string, required bool) {
		path := kind + "." + name
		switch other, dup := taken[name]; {
		case !providerName.MatchString(name):
			errs = append(errs, &otogi.SettingError{Path: path, Err: badName})
		case dup:
			errs = append(errs, &otogi.SettingError{Path: path, Err: fmt.Errorf("%s provider has the name", aKind(other))})
		default:
			taken[name] = kind
		}
		if (required || base != "") && !httpURL(base) {
			errs = append(errs, &otogi.SettingError{Path: path + ".base_url", Err: fmt.Errorf("%q: want an absolute http(s) URL", base)})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Gemini)) {
		check(kindGemini, name, c.Gemini[name].BaseURL, false)
	}
	for _, name := range slices.Sorted(maps.Keys(c.OpenAI)) {
		check(kindOpenAI, name, c.OpenAI[name].BaseURL, true)
	}
	for _, name := range slices.Sorted(maps.Keys(c.TypeSafe)) {
		check(kindTypeSafe, name, c.TypeSafe[name].BaseURL, false)
	}
	return errs
}

// aKind is a kind as a sentence names one of it: "a Gemini".
func aKind(kind string) string {
	switch kind {
	case kindGemini:
		return "a Gemini"
	case kindTypeSafe:
		return "a TypeSafe"
	default:
		return "an OpenAI-compatible"
	}
}

// httpURL reports an absolute http or https URL.
func httpURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// buildProviders constructs the providers of the settings, by name, with
// the keys secret holds. It does no I/O.
func buildProviders(c modelsSettings, secret func(name string) (string, bool), recorder otogi.Recorder, log *slog.Logger) (providers, error) {
	out := providers{llm: map[string]llm.Provider{}, decision: map[string]contract.Provider{}, kinds: map[string]string{}}
	for _, name := range slices.Sorted(maps.Keys(c.Gemini)) {
		g := c.Gemini[name]
		key, err := g.APIKey.Resolve(secret)
		if err != nil {
			return providers{}, &otogi.SettingError{Path: "gemini." + name + ".api_key", Err: err}
		}
		p, err := gemini.New(gemini.Config{Name: name, APIKey: key, BaseURL: g.BaseURL, Recorder: recorder, Logger: log.With("component", "llm:"+name)})
		if err != nil {
			return providers{}, fmt.Errorf("gemini.%s: %w", name, err)
		}
		out.llm[name], out.decision[name], out.kinds[name] = p, p, kindGemini
	}
	for _, name := range slices.Sorted(maps.Keys(c.OpenAI)) {
		o := c.OpenAI[name]
		key, err := o.APIKey.Resolve(secret)
		if err != nil {
			return providers{}, &otogi.SettingError{Path: "openai." + name + ".api_key", Err: err}
		}
		p, err := openai.New(openai.Config{Name: name, BaseURL: o.BaseURL, APIKey: key, Recorder: recorder, Logger: log.With("component", "llm:"+name)})
		if err != nil {
			return providers{}, fmt.Errorf("openai.%s: %w", name, err)
		}
		out.llm[name], out.kinds[name] = p, kindOpenAI
	}
	for _, name := range slices.Sorted(maps.Keys(c.TypeSafe)) {
		t := c.TypeSafe[name]
		key, err := t.APIKey.Resolve(secret)
		if err != nil {
			return providers{}, &otogi.SettingError{Path: "typesafe." + name + ".api_key", Err: err}
		}
		p, err := typesafe.New(typesafe.Config{Name: name, APIKey: key, BaseURL: t.BaseURL})
		if err != nil {
			return providers{}, fmt.Errorf("typesafe.%s: %w", name, err)
		}
		out.decision[name], out.kinds[name] = p, kindTypeSafe
	}
	return out, nil
}

// applyModels builds the providers of the settings and puts them behind
// provider and decider. Modules hold the providers they were built with, so
// the caller rebuilds those; undo puts the providers there were back.
func (y *system) applyModels(c modelsSettings, secret func(name string) (string, bool)) (undo func(), err error) {
	if err := errors.Join(c.validate()...); err != nil {
		return nil, err
	}
	built, err := buildProviders(c, secret, y.recorder, y.log)
	if err != nil {
		return nil, err
	}
	old := y.models.Swap(&built)
	return func() { y.models.Store(old) }, nil
}

// provider finds a language model provider a module's settings name. The
// module refuses one that is not set at the field that names it.
func (y *system) provider(name string) (llm.Provider, error) {
	ps := y.models.Load()
	if p, ok := ps.llm[name]; ok {
		return p, nil
	}
	if kind, ok := ps.kinds[name]; ok {
		return nil, fmt.Errorf("%q offers no language models: %s provider offers decision models only", name, aKind(kind))
	}
	return nil, fmt.Errorf("%q is not among the providers set in Models", name)
}

// decider finds a decision provider a module's settings name, as provider
// does a language model provider.
func (y *system) decider(name string) (contract.Provider, error) {
	ps := y.models.Load()
	if p, ok := ps.decision[name]; ok {
		return p, nil
	}
	if kind, ok := ps.kinds[name]; ok {
		return nil, fmt.Errorf("%q makes no decisions: %s provider offers language models only", name, aKind(kind))
	}
	return nil, fmt.Errorf("%q is not among the providers set in Models", name)
}
