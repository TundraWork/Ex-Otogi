package modulestore

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

func TestStoreIsolationAndPrefixes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	a, b := s.Store("a"), s.Store("b")
	for _, key := range []string{"笔记/1", "笔记/2", "other"} {
		if err := a.Put(ctx, key, []byte(key)); err != nil {
			t.Fatal(err)
		}
	}
	if _, found, _ := b.Get(ctx, "other"); found {
		t.Fatal("module b sees module a's key")
	}
	if keys, err := a.List(ctx, "笔记/"); err != nil || !slices.Equal(keys, []string{"笔记/1", "笔记/2"}) {
		t.Fatalf("List = %v, %v", keys, err)
	}
	if err := a.Delete(ctx, "other"); err != nil {
		t.Fatal(err)
	}
	if err := a.Delete(ctx, "missing"); err != nil {
		t.Fatalf("deleting a missing key: %v", err)
	}
	db, err := s.Database(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE t (x)"); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.Database(ctx, "a"); again != db {
		t.Fatal("Database opened twice")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	if v, found, err := reopened.Store("a").Get(ctx, "笔记/1"); err != nil || !found || string(v) != "笔记/1" {
		t.Fatalf("after reopen = %q, %v, %v", v, found, err)
	}
}

// A module's transaction that reads and then writes, begun while another
// connection is writing, waits for it and reads what it wrote, rather than
// failing at its write.
func TestTransactionWaitsForAWriter(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	db, err := s.Database(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE n (v INTEGER); INSERT INTO n VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	writer, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.ExecContext(ctx, "UPDATE n SET v = 2"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = tx.Rollback() }()
		var v int
		if err := tx.QueryRowContext(ctx, "SELECT v FROM n").Scan(&v); err != nil {
			done <- err
			return
		}
		if _, err := tx.ExecContext(ctx, "UPDATE n SET v = ?", v*10); err != nil {
			done <- err
			return
		}
		done <- tx.Commit()
	}()
	time.Sleep(200 * time.Millisecond) // the other has begun, and read if it could
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the second transaction failed: %v", err)
	}
	var v int
	if err := db.QueryRowContext(ctx, "SELECT v FROM n").Scan(&v); err != nil || v != 20 {
		t.Fatalf("v = %d, %v; want 20", v, err)
	}
}

func TestTimers(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	base := time.Unix(1000, 0)
	due := func(now time.Time) []string {
		var keys []string
		if err := s.DueTimers(ctx, now, []otogi.ModuleID{"m"}, func(m otogi.ModuleID, tm otogi.Timer, attempt int) {
			keys = append(keys, fmt.Sprintf("%s/%s/%s#%d", m, tm.Key, tm.Payload, attempt))
		}); err != nil {
			t.Fatal(err)
		}
		return keys
	}
	_ = s.SetTimer(ctx, "m", "a", base, []byte("1"))
	_ = s.SetTimer(ctx, "m", "b", base.Add(time.Hour), nil)
	_ = s.SetTimer(ctx, "disabled", "x", base, nil) // a module not in the list
	if got := due(base); !slices.Equal(got, []string{"m/a/1#1"}) {
		t.Fatalf("due = %v", got)
	}
	// A failed run is retried later but keeps its due time, and its next run
	// is the second attempt.
	_ = s.RetryTimer(ctx, "m", "a", base, base.Add(time.Minute))
	if got := due(base.Add(30 * time.Second)); len(got) != 0 {
		t.Fatalf("due before retry = %v", got)
	}
	if got := due(base.Add(time.Minute)); !slices.Equal(got, []string{"m/a/1#2"}) {
		t.Fatalf("due at retry = %v", got)
	}
	// Replacing a timer while it runs: finishing the old run keeps the new one.
	_ = s.SetTimer(ctx, "m", "a", base.Add(2*time.Minute), []byte("2"))
	_ = s.FinishTimer(ctx, "m", "a", base)
	if got := due(base.Add(2 * time.Minute)); !slices.Equal(got, []string{"m/a/2#1"}) { // set again: attempts start over
		t.Fatalf("after replace = %v", got)
	}
	_ = s.FinishTimer(ctx, "m", "a", base.Add(2*time.Minute))
	_ = s.CancelTimer(ctx, "m", "b")
	if got := due(base.Add(24 * time.Hour)); len(got) != 0 {
		t.Fatalf("after finish and cancel = %v", got)
	}
}

// A secret is kept under its name with who set it and when; setting it again
// replaces it.
func TestSecrets(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	at := time.UnixMilli(1700000000000)
	for _, secret := range []Secret{
		{Name: "B_TOKEN", Value: "b", By: "Tundra", At: at},
		{Name: "A_TOKEN", Value: "a1", By: "Tundra", At: at},
		{Name: "A_TOKEN", Value: "a2", By: "Luna", At: at.Add(time.Hour)},
	} {
		if err := s.SetSecret(ctx, secret); err != nil {
			t.Fatal(err)
		}
	}
	want := []Secret{{Name: "A_TOKEN", Value: "a2", By: "Luna", At: at.Add(time.Hour)}, {Name: "B_TOKEN", Value: "b", By: "Tundra", At: at}}
	if got, err := s.Secrets(ctx); err != nil || !slices.Equal(got, want) {
		t.Fatalf("Secrets = %+v, %v", got, err)
	}
	if err := s.DeleteSecret(ctx, "A_TOKEN"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Secrets(ctx); err != nil || !slices.Equal(got, want[1:]) {
		t.Fatalf("after delete: %+v, %v", got, err)
	}
}

// Every revision of the llm section saved with one Gemini provider names
// it gemini once migrated, keeping who saved it and when; nothing else
// changes: other sections and modules, and settings already of the new
// shape, even with a provider named api_key.
func TestMigrationNamesTheOneGeminiProvider(t *testing.T) {
	ctx := context.Background()
	db, err := openSQLite(filepath.Join(t.TempDir(), "modules.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, sub)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 7); err != nil {
		t.Fatal(err)
	}
	rows := []struct {
		module   string
		revision int
		saved    string
		migrated string
	}{
		{"system:llm", 1, `{"gemini":{"api_key":"${K}"}}`, `{"gemini":{"gemini":{"api_key":"${K}"}}}`},
		{"system:llm", 2, `{"gemini":{"api_key":"${K}","base_url":"https://g.test"},"openai":{"deepseek":{"base_url":"https://d.test","api_key":"${D}"}}}`,
			`{"gemini":{"gemini":{"api_key":"${K}","base_url":"https://g.test"}},"openai":{"deepseek":{"base_url":"https://d.test","api_key":"${D}"}}}`},
		{"system:llm", 3, `{"openai":{"deepseek":{"base_url":"https://d.test","api_key":"${D}"}}}`, `{"openai":{"deepseek":{"base_url":"https://d.test","api_key":"${D}"}}}`},
		{"system:llm", 4, `{"gemini":{"api_key":{"api_key":"${K}"}}}`, `{"gemini":{"api_key":{"api_key":"${K}"}}}`},
		{"system:general", 1, `{"gemini":{"api_key":"${K}"}}`, `{"gemini":{"api_key":"${K}"}}`},
		{"chat", 1, `{"gemini":{"api_key":"${K}"}}`, `{"gemini":{"api_key":"${K}"}}`},
	}
	for _, r := range rows {
		if _, err := db.ExecContext(ctx, "INSERT INTO module_settings (module, revision, enabled, settings, by, at) VALUES (?, ?, false, ?, 'Tundra', ?)",
			r.module, r.revision, r.saved, 1000+r.revision); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := provider.UpTo(ctx, 8); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		var settings, by string
		var at int64
		if err := db.QueryRowContext(ctx, "SELECT settings, by, at FROM module_settings WHERE module = ? AND revision = ?", r.module, r.revision).Scan(&settings, &by, &at); err != nil {
			t.Fatal(err)
		}
		if settings != r.migrated || by != "Tundra" || at != int64(1000+r.revision) {
			t.Errorf("%s %d: %s by %s at %d, want %s", r.module, r.revision, settings, by, at, r.migrated)
		}
	}
}

// migrateTo8 opens a store at migration 8, before the models section.
func migrateTo8(t *testing.T) (*sql.DB, *goose.Provider) {
	t.Helper()
	db, err := openSQLite(filepath.Join(t.TempDir(), "modules.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, sub)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(context.Background(), 8); err != nil {
		t.Fatal(err)
	}
	return db, provider
}

// savedRevision is one row of module_settings.
type savedRevision struct {
	module   string
	revision int
	enabled  bool
	settings string
}

func insertRevisions(t *testing.T, db *sql.DB, rows []savedRevision) {
	t.Helper()
	for _, r := range rows {
		if _, err := db.Exec("INSERT INTO module_settings (module, revision, enabled, settings, by, at) VALUES (?, ?, ?, ?, 'Tundra', ?)",
			r.module, r.revision, r.enabled, r.settings, 1000+r.revision); err != nil {
			t.Fatal(err)
		}
	}
}

// revisionsOf is a module's revisions after the migration, oldest first, as
// "revision enabled settings by".
func revisionsOf(t *testing.T, db *sql.DB, module string) []string {
	t.Helper()
	rows, err := db.Query("SELECT revision, enabled, settings, by FROM module_settings WHERE module = ? ORDER BY revision", module)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var revision int
		var enabled bool
		var settings, by string
		if err := rows.Scan(&revision, &enabled, &settings, &by); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%d %v %s %s", revision, enabled, settings, by))
	}
	return out
}

// The llm section and its model lists become the models section; the key
// and endpoint of the decision module's latest revision, while it is on,
// become the provider named typesafe in a new revision of the section, with
// the endpoint's /systemone taken off; and every revision of the module that
// has jev names it, with jev's model (jev-latest when unset) and timeout.
// Revisions keep who saved them and when; other modules do not change.
func TestMigrationMovesJevToTheModelsSection(t *testing.T) {
	ctx := context.Background()
	db, provider := migrateTo8(t)
	insertRevisions(t, db, []savedRevision{
		{"system:llm", 1, false, `{"gemini":{"gemini":{"api_key":"${K}"}}}`},
		{"system:llm", 2, false, `{"gemini":{"gemini":{"api_key":"${K}"}},"openai":{"deepseek":{"base_url":"https://d.test","api_key":"${D}"}}}`},
		{"decision", 1, true, `{"jev":{"api_key":"${OLD}","model":"jev-1.14.0","timeout":"3s"}}`},
		{"decision", 2, true, `{"jev":{"api_key":"${T}","base_url":"https://gw.test/ts/v1/systemone/","model":"","timeout":""}}`},
		{"chat", 1, true, `{"jev":{"api_key":"${T}"}}`},
	})
	if _, err := db.Exec("INSERT INTO kv (module, key, value, updated_at) VALUES ('system:llm', 'models/gemini', '{}', 1)"); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if got := revisionsOf(t, db, "system:llm"); got != nil {
		t.Errorf("system:llm left: %v", got)
	}
	got := revisionsOf(t, db, "system:models")
	want := []string{
		`1 false {"gemini":{"gemini":{"api_key":"${K}"}}} Tundra`,
		`2 false {"gemini":{"gemini":{"api_key":"${K}"}},"openai":{"deepseek":{"base_url":"https://d.test","api_key":"${D}"}}} Tundra`,
		`3 false {"gemini":{"gemini":{"api_key":"${K}"}},"openai":{"deepseek":{"base_url":"https://d.test","api_key":"${D}"}},"typesafe":{"typesafe":{"api_key":"${T}","base_url":"https://gw.test/ts/v1"}}} migration 00009`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("system:models =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	var at int64
	if err := db.QueryRow("SELECT at FROM module_settings WHERE module = 'system:models' AND revision = 3").Scan(&at); err != nil || time.Since(time.UnixMilli(at)).Abs() > time.Minute {
		t.Errorf("the new revision's at = %d, %v; want now", at, err)
	}
	got = revisionsOf(t, db, "decision")
	want = []string{
		`1 true {"steps":[{"provider":"typesafe","model":"jev-1.14.0"}],"timeout":"3s"} Tundra`,
		`2 true {"steps":[{"provider":"typesafe","model":"jev-latest"}]} Tundra`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("decision =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := revisionsOf(t, db, "chat"); !slices.Equal(got, []string{`1 true {"jev":{"api_key":"${T}"}} Tundra`}) {
		t.Errorf("chat = %v", got)
	}
	var module string
	if err := db.QueryRow("SELECT module FROM kv WHERE key = 'models/gemini'").Scan(&module); err != nil || module != "system:models" {
		t.Errorf("the model list is under %q, %v", module, err)
	}
}

// A section never saved gets its first revision with the provider, whose
// endpoint, unset, stays unset; a module that is off, or a name another
// provider has, adds none, while the module's revisions still name it.
func TestMigrationAddsTheProviderOnlyWhenItCan(t *testing.T) {
	for _, c := range []struct {
		name   string
		rows   []savedRevision
		models []string
	}{
		{"section never saved", []savedRevision{{"decision", 1, true, `{"jev":{"api_key":"${T}"}}`}},
			[]string{`1 false {"typesafe":{"typesafe":{"api_key":"${T}"}}} migration 00009`}},
		{"endpoint of another kind", []savedRevision{{"decision", 1, true, `{"jev":{"api_key":"${T}","base_url":"https://gw.test/jev"}}`}},
			[]string{`1 false {"typesafe":{"typesafe":{"api_key":"${T}","base_url":"https://gw.test/jev"}}} migration 00009`}},
		{"module off", []savedRevision{{"decision", 1, false, `{"jev":{"api_key":"${T}"}}`}}, nil},
		{"no key", []savedRevision{{"decision", 1, true, `{"jev":{"model":"jev-latest"}}`}}, nil},
		{"name taken", []savedRevision{
			{"system:llm", 1, false, `{"openai":{"typesafe":{"base_url":"https://t.test","api_key":"${D}"}}}`},
			{"decision", 1, true, `{"jev":{"api_key":"${T}"}}`},
		}, []string{`1 false {"openai":{"typesafe":{"base_url":"https://t.test","api_key":"${D}"}}} Tundra`}},
		{"already the new shape", []savedRevision{{"decision", 1, true, `{"steps":[{"provider":"gemini","model":"gemini-decision-1"}]}`}}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			db, provider := migrateTo8(t)
			insertRevisions(t, db, c.rows)
			if _, err := provider.Up(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := revisionsOf(t, db, "system:models"); !slices.Equal(got, c.models) {
				t.Errorf("system:models = %v, want %v", got, c.models)
			}
			decision := revisionsOf(t, db, "decision")
			if want := `{"steps":[{"provider":"`; len(decision) != 1 || !strings.Contains(decision[0], want) {
				t.Errorf("decision = %v", decision)
			}
		})
	}
}
