package main

import (
	"context"
	"database/sql"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite" // database/sql driver "sqlite"
)

// Language model settings saved when gemini was one provider are migrated
// to the provider named gemini: it is built from them, and they save again
// as they are, so they hold to the settings' schema.
func TestLLMSettingsOfOneGeminiStillServe(t *testing.T) {
	t.Setenv("OTOGI_TEST_GEMINI_KEY", "value-gemini")
	dir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(dir, "modules.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, os.DirFS("../../internal/adapter/modulestore/migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(context.Background(), 7); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO module_settings (module, revision, enabled, settings, by, at) VALUES ('system:llm', 1, false, ?, 'Tundra', 1)",
		`{"gemini":{"api_key":"${OTOGI_TEST_GEMINI_KEY}"}}`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	_, do := apiHarnessIn(t, dir, slog.New(slog.DiscardHandler))
	if _, body := do("GET", "/api/system/models/providers", "", "", 200); !strings.Contains(body, `{"name":"gemini","kind":"gemini","uses":["language","decision"],"models":[],"decision_models":[]}`) {
		t.Fatalf("providers: %s", body)
	}
	_, body := do("GET", "/api/system/models/settings", "", "", 200)
	settings := `{"gemini":{"gemini":{"api_key":"${OTOGI_TEST_GEMINI_KEY}"}}}`
	if !strings.Contains(body, `"settings":`+settings) || !strings.Contains(body, `"by":"Tundra"`) {
		t.Fatalf("settings: %s", body)
	}
	do("PUT", "/api/system/models/settings", `"1"`, settings, 200)
}

// Settings saved when Jev was the decision module's own are migrated: its
// key is the TypeSafe provider named typesafe in Models, which the module
// names, and the module starts with it; the history of the section shows
// the migration's revision.
func TestJevSettingsStillServe(t *testing.T) {
	t.Setenv("OTOGI_TEST_GEMINI_KEY", "value-gemini")
	t.Setenv("OTOGI_TEST_JEV_KEY", "value-jev")
	dir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(dir, "modules.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, os.DirFS("../../internal/adapter/modulestore/migrations"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(context.Background(), 8); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ module, settings string }{
		{"system:llm", `{"gemini":{"gemini":{"api_key":"${OTOGI_TEST_GEMINI_KEY}"}}}`},
		{"decision", `{"jev":{"api_key":"${OTOGI_TEST_JEV_KEY}","model":"jev-1.14.0"}}`},
	} {
		if _, err := db.Exec("INSERT INTO module_settings (module, revision, enabled, settings, by, at) VALUES (?, 1, true, ?, 'Tundra', 1)", row.module, row.settings); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	_, do := apiHarnessIn(t, dir, slog.New(slog.DiscardHandler))
	if _, body := do("GET", "/api/system/models/providers", "", "", 200); !strings.Contains(body, `{"name":"typesafe","kind":"typesafe","uses":["decision"],"models":[],"decision_models":[]}`) {
		t.Fatalf("providers: %s", body)
	}
	if _, body := do("GET", "/api/system/models/settings", "", "", 200); !strings.Contains(body, `"revision":2`) || !strings.Contains(body, `"by":"migration 00009"`) ||
		!strings.Contains(body, `"typesafe":{"typesafe":{"api_key":"${OTOGI_TEST_JEV_KEY}"}}`) {
		t.Fatalf("models settings: %s", body)
	}
	if _, body := do("GET", "/api/modules/decision/settings", "", "", 200); !strings.Contains(body, `"settings":{"steps":[{"provider":"typesafe","model":"jev-1.14.0"}]}`) {
		t.Fatalf("decision settings: %s", body)
	}
	// The harness starts no modules: the decision module builds with the
	// provider, so it has no problem to show.
	if _, body := do("GET", "/api/modules", "", "", 200); !strings.Contains(body, `{"id":"decision","enabled":true,"running":false,"revision":1,"allowlists":[]`) {
		t.Fatalf("modules: %s", body)
	}
}
