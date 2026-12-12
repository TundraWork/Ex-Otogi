package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TundraWork/Ex-Otogi/internal/adapter/management"
	"github.com/TundraWork/Ex-Otogi/internal/adapter/telegram"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

var probeAccount = management.TelegramLoginAccount{AppID: 1, AppHash: "${APP_HASH}"}

// loginsOf returns logins taking steps, in a data directory of their own,
// with the secret APP_HASH set, and what they record and log.
func loginsOf(t *testing.T, steps loginSteps, running ...TelegramAccount) (*telegramLogins, *records, *bytes.Buffer) {
	t.Helper()
	rec, log := &records{}, &bytes.Buffer{}
	secret := func(context.Context) (func(string) (string, bool), error) {
		return func(name string) (string, bool) { return "abc", name == "APP_HASH" }, nil
	}
	return newTelegramLogins(steps, t.TempDir(), secret, running, rec, slog.New(slog.NewTextHandler(log, nil))), rec, log
}

// counted counts the calls of each step.
func counted(steps loginSteps, calls *atomic.Int32) loginSteps {
	loggedIn, sendCode, signIn, password := steps.loggedIn, steps.sendCode, steps.signIn, steps.password
	steps.loggedIn = func(ctx context.Context, cfg telegram.SessionConfig) (string, bool, error) {
		calls.Add(1)
		return loggedIn(ctx, cfg)
	}
	steps.sendCode = func(ctx context.Context, cfg telegram.SessionConfig, phone string) (telegram.SentCode, error) {
		calls.Add(1)
		return sendCode(ctx, cfg, phone)
	}
	steps.signIn = func(ctx context.Context, cfg telegram.SessionConfig, phone, hash, code string) (string, error) {
		calls.Add(1)
		return signIn(ctx, cfg, phone, hash, code)
	}
	steps.password = func(ctx context.Context, cfg telegram.SessionConfig, pw string) (string, error) {
		calls.Add(1)
		return password(ctx, cfg, pw)
	}
	return steps
}

func wantStep(t *testing.T, got management.TelegramLoginStep, err error, want management.TelegramLoginStep) {
	t.Helper()
	if err != nil || got != want {
		t.Fatalf("got %+v, %v; want %+v", got, err, want)
	}
}

func TestLoginStepsInOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l, _, _ := loginsOf(t, telegramOf(false, false))
	step, err := l.Start(ctx, "probe", probeAccount, "tundra")
	wantStep(t, step, err, management.TelegramLoginStep{Step: "phone"})
	if _, err := l.Code(ctx, "probe", "12345", "tundra"); !errors.Is(err, management.ErrLoginStep) || !strings.Contains(err.Error(), "waits for the phone") {
		t.Fatalf("code before phone: %v", err)
	}
	step, err = l.Phone(ctx, "probe", "+8190", "tundra")
	wantStep(t, step, err, management.TelegramLoginStep{Step: "code", Via: "app"})
	step, err = l.Code(ctx, "probe", "12345", "tundra")
	wantStep(t, step, err, management.TelegramLoginStep{Step: "done", As: "Mio (@mio, id 7)"})
	if _, err := l.Code(ctx, "probe", "12345", "tundra"); !errors.Is(err, management.ErrNotFound) {
		t.Fatalf("code after done: %v", err)
	}

	if _, err := l.Start(ctx, "probe", probeAccount, "tundra"); err != nil {
		t.Fatal(err)
	}
	if err := l.Cancel(ctx, "probe", "tundra"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Phone(ctx, "probe", "+8190", "tundra"); !errors.Is(err, management.ErrNotFound) {
		t.Fatalf("phone after cancel: %v", err)
	}
}

// A wrong code or password is refused at its field, and the same step can be
// taken again.
func TestAWrongCodeKeepsTheStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l, _, _ := loginsOf(t, telegramOf(true, false))
	if _, err := l.Start(ctx, "probe", probeAccount, "tundra"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Phone(ctx, "probe", "+1", "tundra"); !errors.Is(err, otogi.ErrInvalid) {
		t.Fatalf("wrong phone: %v", err)
	}
	if _, err := l.Phone(ctx, "probe", "+8190", "tundra"); err != nil {
		t.Fatal(err)
	}
	var refused *otogi.SettingError
	if _, err := l.Code(ctx, "probe", "1", "tundra"); !errors.As(err, &refused) || refused.Path != "code" {
		t.Fatalf("wrong code: %v", err)
	}
	step, err := l.Code(ctx, "probe", "12345", "tundra")
	wantStep(t, step, err, management.TelegramLoginStep{Step: "password", Hint: "the cat"})
	if _, err := l.Password(ctx, "probe", "dog", "tundra"); !errors.As(err, &refused) || refused.Path != "password" {
		t.Fatalf("wrong password: %v", err)
	}
	step, err = l.Password(ctx, "probe", "secret", "tundra")
	wantStep(t, step, err, management.TelegramLoginStep{Step: "done", As: "Mio (@mio, id 7)"})
}

// A logged-in session is done at once, whether the start finds it so or
// Telegram answers the phone number with it, and leaves no login under way.
func TestAlreadyLoggedIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	steps := telegramOf(false, false)
	steps.loggedIn = func(context.Context, telegram.SessionConfig) (string, bool, error) {
		return "Mio (@mio, id 7)", true, nil
	}
	l, _, _ := loginsOf(t, steps)
	step, err := l.Start(ctx, "probe", probeAccount, "tundra")
	wantStep(t, step, err, management.TelegramLoginStep{Step: "done", As: "Mio (@mio, id 7)"})
	if _, err := l.Phone(ctx, "probe", "+8190", "tundra"); !errors.Is(err, management.ErrNotFound) {
		t.Fatalf("phone after done: %v", err)
	}

	steps = telegramOf(false, false)
	steps.sendCode = func(context.Context, telegram.SessionConfig, string) (telegram.SentCode, error) {
		return telegram.SentCode{Who: "Mio (@mio, id 7)"}, nil
	}
	l, _, _ = loginsOf(t, steps)
	if _, err := l.Start(ctx, "probe", probeAccount, "tundra"); err != nil {
		t.Fatal(err)
	}
	step, err = l.Phone(ctx, "probe", "+8190", "tundra")
	wantStep(t, step, err, management.TelegramLoginStep{Step: "done", As: "Mio (@mio, id 7)"})
	if _, err := l.Code(ctx, "probe", "12345", "tundra"); !errors.Is(err, management.ErrNotFound) {
		t.Fatalf("code after done: %v", err)
	}
}

func TestStartingAgainDropsTheProgress(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l, _, _ := loginsOf(t, telegramOf(false, true))
	if _, err := l.Start(ctx, "probe", probeAccount, "tundra"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Phone(ctx, "probe", "+8190", "tundra"); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Code(ctx, "probe", "12345", "tundra"); !errors.Is(err, telegram.ErrCodeExpired) {
		t.Fatalf("expired code: %v", err)
	}
	step, err := l.Start(ctx, "probe", probeAccount, "tundra")
	wantStep(t, step, err, management.TelegramLoginStep{Step: "phone"})
	if _, err := l.Code(ctx, "probe", "12345", "tundra"); !errors.Is(err, management.ErrLoginStep) {
		t.Fatalf("code after starting again: %v", err)
	}
	if _, err := l.Phone(ctx, "probe", "+8190", "tundra"); err != nil {
		t.Fatal(err)
	}
	step, err = l.Code(ctx, "probe", "12345", "tundra") // with the new code's hash
	wantStep(t, step, err, management.TelegramLoginStep{Step: "done", As: "Mio (@mio, id 7)"})
}

// A login must not write the session file of an account this process runs:
// two processes writing one file break it.
func TestARunningAccountCannotLogIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var calls atomic.Int32
	main := TelegramAccount{Account: "main", Session: filepath.Join(t.TempDir(), "main.json")}
	l, _, _ := loginsOf(t, counted(telegramOf(false, false), &calls), main)
	for _, tc := range []struct {
		account string
		session string
	}{{"main", ""}, {"other", main.Session}} {
		settings := probeAccount
		settings.Session = tc.session
		if _, err := l.Start(ctx, tc.account, settings, "tundra"); !errors.Is(err, management.ErrInUse) {
			t.Errorf("%s with session %q: %v", tc.account, tc.session, err)
		}
	}
	if calls.Load() != 0 {
		t.Errorf("Telegram was called %d times", calls.Load())
	}
}

// A login checks the account as a save does, before connecting, and logs in
// the session file the account's driver will read.
func TestStartChecksTheAccountAsASaveDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var calls atomic.Int32
	var session string
	steps := telegramOf(false, false)
	steps.loggedIn = func(_ context.Context, cfg telegram.SessionConfig) (string, bool, error) {
		session = cfg.SessionPath
		if cfg.AppID != 1 || cfg.AppHash != "abc" {
			t.Errorf("connected with %d %q", cfg.AppID, cfg.AppHash)
		}
		return "", false, nil
	}
	l, _, _ := loginsOf(t, counted(steps, &calls))
	for _, tc := range []struct {
		settings management.TelegramLoginAccount
		field    string
	}{
		{management.TelegramLoginAccount{AppID: 0, AppHash: "${APP_HASH}"}, "app_id"},
		{management.TelegramLoginAccount{AppID: 1, AppHash: "abc"}, "app_hash"},
		{management.TelegramLoginAccount{AppID: 1, AppHash: "${UNSET}"}, "app_hash"},
	} {
		_, err := l.Start(ctx, "probe", tc.settings, "tundra")
		var refused *otogi.SettingError
		if !errors.As(err, &refused) || refused.Path != tc.field {
			t.Errorf("%+v: %v, want a refusal at %s", tc.settings, err, tc.field)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("Telegram was called %d times", calls.Load())
	}
	if _, err := l.Start(ctx, "probe", probeAccount, "tundra"); err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(l.dataDir, "telegram", "probe", "session.json"); session != want {
		t.Errorf("session %s, want %s", session, want)
	}
	settings := probeAccount
	settings.Session = filepath.Join(l.dataDir, "elsewhere.json")
	if _, err := l.Start(ctx, "probe", settings, "tundra"); err != nil || session != settings.Session {
		t.Errorf("session %s, %v; want %s", session, err, settings.Session)
	}
}

// Each step is recorded with who took it and how it went; what logs the
// account in is in neither the records nor the log.
func TestLoginRecordsHoldNoCredentials(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l, rec, log := loginsOf(t, telegramOf(true, false))
	_, _ = l.Start(ctx, "probe", probeAccount, "tundra")
	_, _ = l.Phone(ctx, "probe", "+8190", "tundra")
	_, _ = l.Code(ctx, "probe", "99999", "tundra")
	_, _ = l.Code(ctx, "probe", "12345", "tundra")
	_, _ = l.Password(ctx, "probe", "secret", "tundra")

	type seen struct{ step, next, outcome string }
	var got []seen
	for _, r := range rec.list {
		p := r.Payload.(map[string]any)
		if r.Kind != "telegram.login" || r.Component != "driver:telegram/probe" || r.Account != "probe" || p["by"] != "tundra" {
			t.Errorf("record %+v", r)
		}
		next, _ := p["next"].(string)
		got = append(got, seen{p["step"].(string), next, r.Outcome})
	}
	want := []seen{{"start", "phone", "ok"}, {"phone", "code", "ok"}, {"code", "", "error"}, {"code", "password", "ok"}, {"password", "done", "ok"}}
	if len(got) != len(want) {
		t.Fatalf("records %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("record %d: %+v, want %+v", i, got[i], want[i])
		}
	}
	if as := rec.list[4].Payload.(map[string]any)["as"]; as != "Mio (@mio, id 7)" {
		t.Errorf("as %v", as)
	}
	recorded, err := json.Marshal(rec.list)
	if err != nil {
		t.Fatal(err)
	}
	for _, credential := range []string{"8190", "99999", "12345", "secret", `"hi"`} {
		if bytes.Contains(recorded, []byte(credential)) || strings.Contains(log.String(), credential) {
			t.Errorf("%s is recorded or logged:\n%s\n%s", credential, recorded, log)
		}
	}
}

func TestLoginsOneStepAtATime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var now, most atomic.Int32
	steps := telegramOf(false, false)
	steps.sendCode = func(context.Context, telegram.SessionConfig, string) (telegram.SentCode, error) {
		n := now.Add(1)
		defer now.Add(-1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		time.Sleep(10 * time.Millisecond)
		return telegram.SentCode{Hash: "h"}, nil
	}
	l, _, _ := loginsOf(t, steps)
	var wg sync.WaitGroup
	for _, account := range []string{"a", "b", "c"} {
		if _, err := l.Start(ctx, account, probeAccount, "tundra"); err != nil {
			t.Fatal(err)
		}
		wg.Go(func() {
			if _, err := l.Phone(ctx, account, "+8190", "tundra"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if most.Load() != 1 {
		t.Errorf("%d steps ran at once", most.Load())
	}
}
