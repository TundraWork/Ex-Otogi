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
	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// llmSettings is the language model providers modules can use, the
// system:llm section, each under the name a module uses it by: a name is of
// one provider, Gemini or OpenAI-compatible.
type llmSettings struct {
	Gemini map[string]geminiSettings `json:"gemini,omitempty" doc:"Google Gemini, each under the provider name modules use: lowercase letters, digits, - and _. One key each: a free-tier key and a paid one are two providers, which media's steps can try in turn. Google may use what the free tier is sent to improve its products: see Language model data in docs/security.md."`
	OpenAI map[string]openAISettings `json:"openai,omitempty" doc:"Services that speak the OpenAI Chat Completions API, such as DeepSeek, each under the provider name modules use: lowercase letters, digits, - and _."`
}

type geminiSettings struct {
	APIKey  otogi.Secret `json:"api_key" doc:"The Gemini API key."`
	BaseURL string       `json:"base_url,omitempty" default:"https://generativelanguage.googleapis.com/v1beta" doc:"The API endpoint, with or without its version. A proxy or gateway that speaks the Gemini Interactions API works too."`
}

type openAISettings struct {
	BaseURL string       `json:"base_url" doc:"The API's base, without /chat/completions, for example https://api.deepseek.com or https://api.openai.com/v1."`
	APIKey  otogi.Secret `json:"api_key" doc:"The key that authenticates requests."`
}

// providerName is what an OpenAI-compatible service may be called.
var providerName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// validate checks what the schema cannot say: the names and the addresses.
func (c llmSettings) validate() []error {
	var errs []error
	badName := errors.New("want a name of lowercase letters, digits, - and _")
	for _, name := range slices.Sorted(maps.Keys(c.Gemini)) {
		if !providerName.MatchString(name) {
			errs = append(errs, &otogi.SettingError{Path: "gemini." + name, Err: badName})
		}
		if g := c.Gemini[name]; g.BaseURL != "" && !httpURL(g.BaseURL) {
			errs = append(errs, &otogi.SettingError{Path: "gemini." + name + ".base_url", Err: fmt.Errorf("%q: want an absolute http(s) URL", g.BaseURL)})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.OpenAI)) {
		switch _, inGemini := c.Gemini[name]; {
		case !providerName.MatchString(name):
			errs = append(errs, &otogi.SettingError{Path: "openai." + name, Err: badName})
		case inGemini:
			errs = append(errs, &otogi.SettingError{Path: "openai." + name, Err: errors.New("a Gemini provider has the name")})
		}
		if o := c.OpenAI[name]; !httpURL(o.BaseURL) {
			errs = append(errs, &otogi.SettingError{Path: "openai." + name + ".base_url", Err: fmt.Errorf("%q: want an absolute http(s) URL", o.BaseURL)})
		}
	}
	return errs
}

// httpURL reports an absolute http or https URL.
func httpURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// buildProviders constructs the providers of the settings, by name, with
// the keys secret holds. It does no I/O.
func buildProviders(c llmSettings, secret func(name string) (string, bool), recorder otogi.Recorder, log *slog.Logger) (map[string]llm.Provider, error) {
	providers := map[string]llm.Provider{}
	for _, name := range slices.Sorted(maps.Keys(c.Gemini)) {
		g := c.Gemini[name]
		key, err := g.APIKey.Resolve(secret)
		if err != nil {
			return nil, &otogi.SettingError{Path: "gemini." + name + ".api_key", Err: err}
		}
		p, err := gemini.New(gemini.Config{Name: name, APIKey: key, BaseURL: g.BaseURL, Recorder: recorder, Logger: log.With("component", "llm:"+name)})
		if err != nil {
			return nil, fmt.Errorf("gemini.%s: %w", name, err)
		}
		providers[name] = p
	}
	for _, name := range slices.Sorted(maps.Keys(c.OpenAI)) {
		o := c.OpenAI[name]
		key, err := o.APIKey.Resolve(secret)
		if err != nil {
			return nil, &otogi.SettingError{Path: "openai." + name + ".api_key", Err: err}
		}
		p, err := openai.New(openai.Config{Name: name, BaseURL: o.BaseURL, APIKey: key, Recorder: recorder, Logger: log.With("component", "llm:"+name)})
		if err != nil {
			return nil, fmt.Errorf("openai.%s: %w", name, err)
		}
		providers[name] = p
	}
	return providers, nil
}

// applyLLM builds the providers of the settings and puts them behind
// provider. Modules hold the providers they were built with, so the caller
// rebuilds those; undo puts the providers there were back.
func (y *system) applyLLM(c llmSettings, secret func(name string) (string, bool)) (undo func(), err error) {
	if err := errors.Join(c.validate()...); err != nil {
		return nil, err
	}
	providers, err := buildProviders(c, secret, y.recorder, y.log)
	if err != nil {
		return nil, err
	}
	old := y.providers.Swap(&providers)
	return func() { y.providers.Store(old) }, nil
}

// provider finds a provider a module's settings name. The module refuses
// one that is not set at the field that names it.
func (y *system) provider(name string) (llm.Provider, error) {
	p, ok := (*y.providers.Load())[name]
	if !ok {
		return nil, fmt.Errorf("provider %q is not among the language model providers set in the panel", name)
	}
	return p, nil
}
