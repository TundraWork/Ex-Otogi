package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "otogi.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadConfigDefaultsAndExpansion(t *testing.T) {
	t.Setenv("TEST_TOKEN", "secret")
	cfg, err := loadConfig(writeConfig(t, `
management:
  token: ${TEST_TOKEN}   # ${UNSET_IN_COMMENT} is not expanded
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Management.Token != "secret" || cfg.DataDir != "data" || *cfg.Management.Addr != "127.0.0.1:8090" || !filepath.IsAbs(cfg.path) {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestTypeErrorsReportTheOriginalLine(t *testing.T) {
	_, err := loadConfig(writeConfig(t, "# comment\n\n\nmanagement:\n  oidc:\n    allow: {a: b}\n"))
	if err == nil || !strings.Contains(err.Error(), "line 6") {
		t.Fatalf("error = %v, want line 6", err)
	}
}

func TestLoadConfigRejections(t *testing.T) {
	tests := map[string]struct{ body, want string }{
		"unknown key":        {"telegram: []\n", "field telegram not found"},
		"unset variable":     {"management:\n  token: ${OTOGI_TEST_UNSET}\n", "OTOGI_TEST_UNSET"},
		"panel without oidc": {"management: {public_url: https://otogi.example.com}\n", "management.oidc.issuer"},
		"oidc without allow": {"management: {public_url: https://otogi.example.com, oidc: {issuer: https://opus.name, client_id: c, client_secret: s}}\n", "management.oidc.allow"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := loadConfig(writeConfig(t, test.body))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("loadConfig error = %v, want it to mention %q", err, test.want)
			}
		})
	}
}

// The models section builds each provider under its name and kind: a
// language model provider is found by provider, a decision provider by
// decider, and each says what a name of the other kind offers.
func TestModelProviders(t *testing.T) {
	t.Setenv("TEST_GEMINI_KEY", "k")
	sys := newSystem(new(slog.LevelVar), otogi.NopRecorder{}, slog.New(slog.DiscardHandler))
	settings := modelsSettings{
		Gemini: map[string]geminiSettings{
			"gemini":      {APIKey: "${TEST_GEMINI_KEY}", BaseURL: "https://gateway.example/gemini"},
			"gemini-free": {APIKey: "${TEST_GEMINI_KEY}"},
		},
		OpenAI:   map[string]openAISettings{"deepseek": {APIKey: "${TEST_GEMINI_KEY}", BaseURL: "https://api.deepseek.com"}},
		TypeSafe: map[string]typeSafeSettings{"jev": {APIKey: "${TEST_GEMINI_KEY}"}},
	}
	if _, err := sys.applyModels(settings, os.LookupEnv); err != nil {
		t.Fatal(err)
	}
	for name, kind := range map[string]string{"gemini": "gemini", "gemini-free": "gemini", "deepseek": "openai"} {
		p, err := sys.provider(name)
		if p == nil || err != nil {
			t.Fatalf("%s: %v, %v", name, p, err)
		}
		if got := sys.models.Load().kinds[name]; got != kind {
			t.Errorf("%s: kind %s, want %s", name, got, kind)
		}
	}
	// A Gemini provider makes decisions too, as the same provider.
	for _, name := range []string{"gemini", "gemini-free"} {
		d, err := sys.decider(name)
		if d == nil || err != nil {
			t.Fatalf("decider %s: %v, %v", name, d, err)
		}
		if p, _ := sys.provider(name); any(p) != any(d) {
			t.Errorf("%s: its decisions come from another provider than its language models", name)
		}
	}
	if _, err := sys.decider("deepseek"); err == nil || !strings.Contains(err.Error(), "makes no decisions: an OpenAI-compatible provider offers language models only") {
		t.Errorf("decider deepseek: %v, want that it makes none", err)
	}
	if d, err := sys.decider("jev"); d == nil || err != nil {
		t.Fatalf("decider jev: %v, %v", d, err)
	}
	if _, err := sys.provider("jev"); err == nil || !strings.Contains(err.Error(), "offers no language models") {
		t.Errorf("provider jev: %v, want that it offers none", err)
	}
	if got := providerOf("jev", kindTypeSafe); !slices.Equal(got.Uses, []string{"decision"}) || got.Kind != "typesafe" {
		t.Errorf("jev as the API shows it: %+v", got)
	}
	if got := providerOf("gemini", kindGemini); !slices.Equal(got.Uses, []string{"language", "decision"}) {
		t.Errorf("gemini as the API shows it: %+v", got)
	}
	for _, find := range []func(string) error{
		func(n string) error { _, err := sys.provider(n); return err },
		func(n string) error { _, err := sys.decider(n); return err },
	} {
		if err := find("openai"); err == nil || !strings.Contains(err.Error(), `"openai" is not among the providers set in Models`) {
			t.Fatalf("openai: %v, want an error naming it", err)
		}
	}
}

// No two providers share a name, whatever their kinds.
func TestModelProviderNamesAreOneEach(t *testing.T) {
	settings := modelsSettings{
		Gemini:   map[string]geminiSettings{"main": {APIKey: "${K}"}},
		OpenAI:   map[string]openAISettings{"main": {APIKey: "${K}", BaseURL: "https://d.test"}, "ds": {APIKey: "${K}", BaseURL: "https://d.test"}},
		TypeSafe: map[string]typeSafeSettings{"main": {APIKey: "${K}", BaseURL: "ftp://t.test"}, "Jev": {APIKey: "${K}"}, "ds": {APIKey: "${K}"}},
	}
	var got []string
	for _, err := range settings.validate() {
		got = append(got, err.Error())
	}
	want := []string{
		"openai.main: a Gemini provider has the name",
		"typesafe.Jev: want a name of lowercase letters, digits, - and _",
		"typesafe.ds: an OpenAI-compatible provider has the name",
		"typesafe.main: a Gemini provider has the name",
		`typesafe.main.base_url: "ftp://t.test": want an absolute http(s) URL`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("errors =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
