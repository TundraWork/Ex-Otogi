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
	if _, body := do("GET", "/api/system/llm/providers", "", "", 200); !strings.Contains(body, `{"name":"gemini","kind":"gemini","models":[]}`) {
		t.Fatalf("providers: %s", body)
	}
	_, body := do("GET", "/api/system/llm/settings", "", "", 200)
	settings := `{"gemini":{"gemini":{"api_key":"${OTOGI_TEST_GEMINI_KEY}"}}}`
	if !strings.Contains(body, `"settings":`+settings) || !strings.Contains(body, `"by":"Tundra"`) {
		t.Fatalf("settings: %s", body)
	}
	do("PUT", "/api/system/llm/settings", `"1"`, settings, 200)
}
