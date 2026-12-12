package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/TundraWork/Ex-Otogi/internal/adapter/management"
	"github.com/TundraWork/Ex-Otogi/internal/adapter/telegram"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// telegramLogins are the logins the panel takes a request at a time (see
// management.TelegramLogins). Each step connects to Telegram on its own, so
// between steps a login is only the phone number and the code's hash, kept
// here until it is done, cancelled, or started again.
type telegramLogins struct {
	steps   loginSteps
	dataDir string
	// secret returns how secrets are looked up now: those set in the panel,
	// then the environment.
	secret func(ctx context.Context) (func(string) (string, bool), error)
	// running are the Telegram accounts this process runs, whose session
	// files a login must not write.
	running  []TelegramAccount
	recorder otogi.Recorder
	log      *slog.Logger

	// mu is held for each whole step, connection included: logins are rare
	// and a step takes about a second.
	mu      sync.Mutex
	pending map[string]*pendingLogin
}

type pendingLogin struct {
	session telegram.SessionConfig
	phone   string
	hash    string
	step    string // what it waits for: phone, code, or password
}

func newTelegramLogins(steps loginSteps, dataDir string, secret func(context.Context) (func(string) (string, bool), error), running []TelegramAccount, recorder otogi.Recorder, log *slog.Logger) *telegramLogins {
	return &telegramLogins{steps: steps, dataDir: dataDir, secret: secret, running: running, recorder: recorder, log: log, pending: map[string]*pendingLogin{}}
}

func (l *telegramLogins) Start(ctx context.Context, account string, settings management.TelegramLoginAccount, by string) (step management.TelegramLoginStep, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	start := time.Now()
	defer func() { l.record(ctx, account, "start", by, start, step, err) }()
	a, err := l.resolve(ctx, account, settings)
	if err != nil {
		return step, err
	}
	for _, r := range l.running {
		if r.Account == account || filepath.Clean(r.Session) == filepath.Clean(a.Session) {
			return step, fmt.Errorf("telegram account %q runs with session %s, so it is logged in: %w", r.Account, r.Session, management.ErrInUse)
		}
	}
	delete(l.pending, account)
	session := telegram.SessionConfig{AppID: a.AppID, AppHash: a.AppHash, SessionPath: a.Session}
	who, ok, err := l.steps.loggedIn(ctx, session)
	switch {
	case err != nil:
		return step, err
	case ok:
		return management.TelegramLoginStep{Step: "done", As: who}, nil
	}
	l.pending[account] = &pendingLogin{session: session, step: "phone"}
	return management.TelegramLoginStep{Step: "phone"}, nil
}

// resolve checks the account's settings as a save of the Accounts section
// does, and returns them as its driver would take them.
func (l *telegramLogins) resolve(ctx context.Context, account string, settings management.TelegramLoginAccount) (TelegramAccount, error) {
	c := accountsSettings{Telegram: []telegramSettings{{Account: account, AppID: settings.AppID, AppHash: otogi.Secret(settings.AppHash), Session: settings.Session}}}
	data, err := json.Marshal(c)
	if err != nil {
		return TelegramAccount{}, fmt.Errorf("encode account settings: %w", err)
	}
	if err := sections[accountsSection].check(data); err != nil {
		return TelegramAccount{}, ownFields(err)
	}
	secret, err := l.secret(ctx)
	if err != nil {
		return TelegramAccount{}, err
	}
	accounts, _, err := c.resolve(l.dataDir, secret)
	if err != nil {
		return TelegramAccount{}, ownFields(err)
	}
	return accounts[0], nil
}

// ownFields puts the settings errors about the one account a login checks
// at its own fields: telegram[0].app_id is app_id.
func ownFields(err error) error {
	switch e := err.(type) { //nolint:errorlint // the errors as returned and joined
	case *otogi.SettingError:
		return &otogi.SettingError{Path: strings.TrimPrefix(e.Path, "telegram[0]."), Err: e.Err}
	case interface{ Unwrap() []error }:
		var errs []error
		for _, err := range e.Unwrap() {
			errs = append(errs, ownFields(err))
		}
		return errors.Join(errs...)
	}
	return err
}

func (l *telegramLogins) Phone(ctx context.Context, account, phone, by string) (management.TelegramLoginStep, error) {
	return l.take(ctx, account, "phone", by, func(p *pendingLogin) (management.TelegramLoginStep, error) {
		sent, err := l.steps.sendCode(ctx, p.session, phone)
		switch {
		case err != nil:
			return management.TelegramLoginStep{}, err
		case sent.Who != "":
			return management.TelegramLoginStep{Step: "done", As: sent.Who}, nil
		}
		p.phone, p.hash, p.step = phone, sent.Hash, "code"
		return management.TelegramLoginStep{Step: "code", Via: sent.Via, Length: sent.Length}, nil
	})
}

func (l *telegramLogins) Code(ctx context.Context, account, code, by string) (management.TelegramLoginStep, error) {
	return l.take(ctx, account, "code", by, func(p *pendingLogin) (management.TelegramLoginStep, error) {
		who, err := l.steps.signIn(ctx, p.session, p.phone, p.hash, code)
		var needed *telegram.PasswordNeededError
		switch {
		case errors.As(err, &needed):
			p.step = "password"
			return management.TelegramLoginStep{Step: "password", Hint: needed.Hint}, nil
		case err != nil:
			return management.TelegramLoginStep{}, err
		}
		return management.TelegramLoginStep{Step: "done", As: who}, nil
	})
}

func (l *telegramLogins) Password(ctx context.Context, account, password, by string) (management.TelegramLoginStep, error) {
	return l.take(ctx, account, "password", by, func(p *pendingLogin) (management.TelegramLoginStep, error) {
		who, err := l.steps.password(ctx, p.session, password)
		if err != nil {
			return management.TelegramLoginStep{}, err
		}
		return management.TelegramLoginStep{Step: "done", As: who}, nil
	})
}

// take takes the step the login of account waits for. A step that fails
// leaves the login where it was, to be taken again; one that ends it drops
// it.
func (l *telegramLogins) take(ctx context.Context, account, name, by string, do func(*pendingLogin) (management.TelegramLoginStep, error)) (step management.TelegramLoginStep, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	start := time.Now()
	defer func() { l.record(ctx, account, name, by, start, step, err) }()
	p := l.pending[account]
	switch {
	case p == nil:
		return step, fmt.Errorf("no login of telegram account %q is under way: start one: %w", account, management.ErrNotFound)
	case p.step != name:
		return step, fmt.Errorf("%w: the login of telegram account %q waits for the %s", management.ErrLoginStep, account, p.step)
	}
	step, err = do(p)
	if step.Step == "done" {
		delete(l.pending, account)
	}
	return step, err
}

func (l *telegramLogins) Cancel(ctx context.Context, account, by string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.pending[account]; ok {
		delete(l.pending, account)
		l.record(ctx, account, "cancel", by, time.Now(), management.TelegramLoginStep{}, nil)
	}
	return nil
}

// record records a step as telegram.login. What logs the account in, the
// phone number, the code, the password, and the code's hash, is left out,
// as secret values are.
func (l *telegramLogins) record(ctx context.Context, account, name, by string, start time.Time, step management.TelegramLoginStep, err error) {
	payload := map[string]any{"step": name, "by": by}
	if step.Step != "" {
		payload["next"] = step.Step
	}
	if step.Via != "" {
		payload["via"] = step.Via
	}
	if step.As != "" {
		payload["as"] = step.As
	}
	outcome, attrs := "ok", []any{"account", account, "step", name, "by", by, "next", step.Step}
	if err != nil {
		payload["error"], outcome = err.Error(), "error"
		attrs = append(attrs, "error", err)
	}
	l.log.Info("telegram login", append(attrs, "outcome", outcome)...)
	l.recorder.Record(ctx, otogi.Record{
		At: start, Kind: "telegram.login", Component: "driver:telegram/" + account, Platform: telegram.Platform, Account: otogi.AccountID(account),
		Outcome: outcome, Duration: time.Since(start), Payload: payload,
	})
}
