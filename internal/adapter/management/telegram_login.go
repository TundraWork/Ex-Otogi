package management

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
)

// TelegramLogins logs Telegram accounts in step by step, a request for each
// step: the phone number, the code Telegram sends, and the two-step
// verification password when the account has one. The composition root
// implements it; each step is recorded as telegram.login, without the phone
// number, the code, or the password.
type TelegramLogins interface {
	// Start begins a login of account with settings, which need not be
	// saved: the session file is where the account will run from. Starting
	// again drops what was done. The error is an otogi.ErrInvalid for
	// settings a save refuses, and wraps ErrInUse for an account this
	// process runs, by name or by session file.
	Start(ctx context.Context, account string, settings TelegramLoginAccount, by string) (TelegramLoginStep, error)
	// Phone sends the code for phone, Code signs in with it, and Password
	// gives the two-step verification password. What Telegram refuses is a
	// *otogi.SettingError on phone, code, or password, after which the same
	// step may be taken again. The error wraps ErrNotFound when no login of
	// account is under way, and ErrLoginStep when it waits for another step.
	Phone(ctx context.Context, account, phone, by string) (TelegramLoginStep, error)
	Code(ctx context.Context, account, code, by string) (TelegramLoginStep, error)
	Password(ctx context.Context, account, password, by string) (TelegramLoginStep, error)
	// Cancel drops the login of account under way, if there is one.
	Cancel(ctx context.Context, account, by string) error
}

// ErrLoginStep is the refusal of a login step taken out of order.
var ErrLoginStep = errors.New("out of order")

// TelegramLoginAccount is the account settings a login uses, as the
// Accounts section has them.
type TelegramLoginAccount struct {
	AppID   int    `json:"app_id" minimum:"1" doc:"The application's api_id."`
	AppHash string `json:"app_hash" minLength:"1" doc:"A reference to the secret holding the application's api_hash, such as ${OTOGI_TELEGRAM_APP_HASH}."`
	Session string `json:"session,omitempty" doc:"The session file; unset is telegram/<account>/session.json in the data directory."`
}

// TelegramLoginStep is where a login is.
type TelegramLoginStep struct {
	Step   string `json:"step" enum:"phone,code,password,done" doc:"What the login waits for, or done."`
	Via    string `json:"via,omitempty" enum:"app,sms,call,flash_call,missed_call,email,fragment,firebase" doc:"With code: where Telegram sent it; unset for a way Telegram added later."`
	Length int    `json:"length,omitempty" doc:"With code: how many characters it has, when Telegram says."`
	Hint   string `json:"hint,omitempty" doc:"With password: the hint its owner set."`
	As     string `json:"as,omitempty" doc:"With done: the account logged in, as First Last (@username, id N)."`
}

// The login operations whose requests carry what logs an account in.
var loginCredentials = map[string]bool{"telegram-login-phone": true, "telegram-login-code": true, "telegram-login-password": true}

// TelegramLoginPath names the account a login route is about.
type TelegramLoginPath struct {
	Account string `path:"account" doc:"The account's name, as the Accounts section has it."`
}

type loginStep struct{ Body TelegramLoginStep }

func registerTelegramLogins(api huma.API, logins TelegramLogins) {
	answer := func(step TelegramLoginStep, err error) (*loginStep, error) {
		if err != nil {
			return nil, problem(err)
		}
		return &loginStep{step}, nil
	}
	const base = "/api/system/accounts/telegram/{account}/login"
	tags := []string{"System"}
	huma.Register(api, huma.Operation{OperationID: "telegram-login-start", Method: http.MethodPost, Path: base, Summary: "Start logging a Telegram account in",
		Description: "Uses the settings in the body, saved or not, so a new account can be logged in before it is saved. Starting again drops what was done. Answers done when the session is logged in already. Refused with 409 for an account this process runs, by name or by session file.", Tags: tags},
		func(ctx context.Context, in *struct {
			TelegramLoginPath
			Body TelegramLoginAccount
		},
		) (*loginStep, error) {
			return answer(logins.Start(ctx, in.Account, in.Body, caller(ctx)))
		})
	huma.Register(api, huma.Operation{OperationID: "telegram-login-phone", Method: http.MethodPost, Path: base + "/phone", Summary: "Send a Telegram login code to the account's phone number",
		Description: "A number Telegram refuses is a 422 at phone, and may be sent again. Answers done when Telegram logged the session in without a code.", Tags: tags},
		func(ctx context.Context, in *struct {
			TelegramLoginPath
			Body struct {
				Phone string `json:"phone" minLength:"1" doc:"In international format, such as +81 90 1234 5678."`
			}
		},
		) (*loginStep, error) {
			return answer(logins.Phone(ctx, in.Account, in.Body.Phone, caller(ctx)))
		})
	huma.Register(api, huma.Operation{OperationID: "telegram-login-code", Method: http.MethodPost, Path: base + "/code", Summary: "Sign a Telegram account in with the code Telegram sent",
		Description: "A wrong or expired code is a 422 at code; a wrong one may be sent again, and an expired one needs the login started again. Answers password for an account with two-step verification.", Tags: tags},
		func(ctx context.Context, in *struct {
			TelegramLoginPath
			Body struct {
				Code string `json:"code" minLength:"1"`
			}
		},
		) (*loginStep, error) {
			return answer(logins.Code(ctx, in.Account, in.Body.Code, caller(ctx)))
		})
	huma.Register(api, huma.Operation{OperationID: "telegram-login-password", Method: http.MethodPost, Path: base + "/password", Summary: "Finish a Telegram login with the two-step verification password",
		Description: "A wrong password is a 422 at password, and may be sent again.", Tags: tags},
		func(ctx context.Context, in *struct {
			TelegramLoginPath
			Body struct {
				Password string `json:"password" minLength:"1"`
			}
		},
		) (*loginStep, error) {
			return answer(logins.Password(ctx, in.Account, in.Body.Password, caller(ctx)))
		})
	huma.Register(api, huma.Operation{OperationID: "telegram-login-cancel", Method: http.MethodDelete, Path: base, Summary: "Drop a Telegram login under way", DefaultStatus: http.StatusNoContent, Tags: tags},
		func(ctx context.Context, in *TelegramLoginPath) (*struct{}, error) {
			if err := logins.Cancel(ctx, in.Account, caller(ctx)); err != nil {
				return nil, problem(err)
			}
			return nil, nil
		})
}
