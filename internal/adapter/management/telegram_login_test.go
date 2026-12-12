package management

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// fakeLogins answers each step by what was typed, and notes who took it.
type fakeLogins struct{ by []string }

func (f *fakeLogins) Start(_ context.Context, account string, s TelegramLoginAccount, by string) (TelegramLoginStep, error) {
	f.by = append(f.by, "start "+account+" "+by)
	switch {
	case account == "main":
		return TelegramLoginStep{}, fmt.Errorf("telegram account %q runs: %w", account, ErrInUse)
	case s.AppHash == "plain":
		return TelegramLoginStep{}, &otogi.SettingError{Path: "app_hash", Err: errors.New("want a reference to a secret")}
	}
	return TelegramLoginStep{Step: "phone"}, nil
}

func (f *fakeLogins) Phone(_ context.Context, account, phone, by string) (TelegramLoginStep, error) {
	f.by = append(f.by, "phone "+by)
	if account == "idle" {
		return TelegramLoginStep{}, fmt.Errorf("no login of %q is under way: %w", account, ErrNotFound)
	}
	return TelegramLoginStep{Step: "code", Via: "app", Length: 5}, nil
}

func (f *fakeLogins) Code(_ context.Context, account, code, by string) (TelegramLoginStep, error) {
	f.by = append(f.by, "code "+by)
	switch code {
	case "12345":
		return TelegramLoginStep{Step: "password", Hint: "the cat"}, nil
	case "early":
		return TelegramLoginStep{}, fmt.Errorf("%w: the login of %q waits for the phone", ErrLoginStep, account)
	}
	return TelegramLoginStep{}, &otogi.SettingError{Path: "code", Err: errors.New("wrong code")}
}

func (f *fakeLogins) Password(_ context.Context, _, password, by string) (TelegramLoginStep, error) {
	f.by = append(f.by, "password "+by)
	if password == "slow" {
		return TelegramLoginStep{}, fmt.Errorf("telegram: Telegram asks to wait 30s before trying again: %w", otogi.ErrUnavailable)
	}
	return TelegramLoginStep{Step: "done", As: "Mio (@mio, id 7)"}, nil
}

func (f *fakeLogins) Cancel(_ context.Context, _, by string) error {
	f.by = append(f.by, "cancel "+by)
	return nil
}

func TestLoginRoutes(t *testing.T) {
	fake := &fakeLogins{}
	handler, err := newHandler(ServerConfig{Token: "secret", Events: openLog(t), Status: func(context.Context) Status { return Status{} },
		Ready: func() bool { return true }, Shutdown: func() {}, TelegramLogins: fake})
	if err != nil {
		t.Fatal(err)
	}
	const login = "/api/system/accounts/telegram/probe/login"
	for _, c := range []struct {
		method, path, body string
		code               int
		contains           string
	}{
		{"POST", login, `{"app_id":1,"app_hash":"${APP_HASH}"}`, 200, `{"step":"phone"}`},
		{"POST", login, `{"app_id":0,"app_hash":"${APP_HASH}"}`, 422, `"location":"body.app_id"`},
		{"POST", login, `{"app_id":1,"app_hash":"plain"}`, 422, `"location":"app_hash"`},
		{"POST", "/api/system/accounts/telegram/main/login", `{"app_id":1,"app_hash":"${APP_HASH}"}`, 409, "runs"},
		{"POST", login + "/phone", `{"phone":"+8190"}`, 200, `{"step":"code","via":"app","length":5}`},
		{"POST", login + "/phone", `{"phone":""}`, 422, `"location":"body.phone"`},
		{"POST", "/api/system/accounts/telegram/idle/login/phone", `{"phone":"+8190"}`, 404, "under way"},
		{"POST", login + "/code", `{"code":"1"}`, 422, `"message":"wrong code","location":"code"`},
		{"POST", login + "/code", `{"code":"early"}`, 409, "waits for the phone"},
		{"POST", login + "/code", `{"code":"12345"}`, 200, `{"step":"password","hint":"the cat"}`},
		{"POST", login + "/password", `{"password":""}`, 422, `"location":"body.password"`},
		{"POST", login + "/password", `{"password":"slow"}`, 503, "30s"},
		{"POST", login + "/password", `{"password":"pw"}`, 200, `{"step":"done","as":"Mio (@mio, id 7)"}`},
		{"DELETE", login, "", 204, ""},
	} {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		req.Header.Set("Authorization", "Bearer secret")
		if c.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.contains) {
			t.Errorf("%s %s %s: %d %s, want %d with %s", c.method, c.path, c.body, rec.Code, rec.Body, c.code, c.contains)
		}
	}
	if fake.by[0] != "start probe management API" {
		t.Errorf("by %v", fake.by)
	}
}

// A refused login step does not echo what was typed: huma's validation
// errors carry the value.
func TestRefusedLoginStepsHoldNoValue(t *testing.T) {
	handler, err := newHandler(ServerConfig{Token: "secret", Events: openLog(t), Status: func(context.Context) Status { return Status{} },
		Ready: func() bool { return true }, Shutdown: func() {}, TelegramLogins: &fakeLogins{}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/system/accounts/telegram/probe/login/password", strings.NewReader(`{"password":"hunter2","extra":1}`))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity || strings.Contains(rec.Body.String(), "hunter2") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}
