package management

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/TundraWork/Ex-Otogi/pkg/chat"
	"github.com/TundraWork/Ex-Otogi/pkg/media"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// ServerConfig configures the management HTTP API.
type ServerConfig struct {
	// Addr is the listen address, for example "127.0.0.1:8090".
	Addr string
	// Token, if set, is required as a bearer token on /api routes. It must be
	// set when Addr is not a loopback address.
	Token string
	// Events is the event log to query.
	Events *EventLog
	// Status returns the process's health for GET /api/status.
	Status func(ctx context.Context) Status
	// Running returns the deliveries modules are handling now, longest
	// running first.
	Running func() []Running
	// Ready reports whether the process should receive work (GET /readyz).
	Ready func() bool
	// Shutdown starts a graceful shutdown (POST /api/shutdown).
	Shutdown func()
	// Restart starts the same shutdown, for the process to end as one to be
	// started again (POST /api/restart); by is who asked.
	Restart func(by string)
	// ConfigFile is the config file's path and DataDir the data directory,
	// which GET /api/system/startup reports with what else the file sets.
	ConfigFile, DataDir string
	// Modules serves the module, allowlist, and chat routes; without it
	// they are absent.
	Modules Modules
	// System serves the routes of the settings outside modules; without it
	// they are absent.
	System System
	// Secrets serves the secret routes; without it they are absent.
	Secrets Secrets
	// TelegramLogins serves the Telegram login routes; without it they are
	// absent.
	TelegramLogins TelegramLogins
	// Stickers returns the running media module's sticker service, or
	// false when it is not running; without it the sticker routes are absent.
	Stickers func() (media.StickerAdmin, bool)
	// Memory returns the running chat module's memory service, or false
	// when it is not running; without it the memory routes are absent.
	Memory func() (chat.MemoryAdmin, bool)
	// Media fetches media people sent through the platform's driver.
	Media func(context.Context, otogi.Destination, otogi.MediaSource) ([]byte, error)
	// Describer returns the running media module's service, or false when
	// it is not running: the chat routes serve the pictures it keeps and
	// give its descriptions, when it is.
	Describer func() (media.Describer, bool)
	// Version is the build, as the OpenAPI document names it.
	Version string
	// PublicURL is the panel's origin, such as https://otogi.example.com,
	// where the identity provider sends browsers back. Empty turns panel
	// sign-in off.
	PublicURL string
	// OIDC is the identity provider the panel signs in with; required with
	// PublicURL.
	OIDC OIDC
	// CookieKey signs and encrypts session cookies (see LoadCookieKey);
	// required with PublicURL.
	CookieKey []byte
	// Panel is the built control panel, served at every path outside /api/.
	Panel fs.ReadDirFS
	// Logger receives server errors.
	Logger *slog.Logger
}

// Server is a running management API.
type Server struct {
	http *http.Server
	ln   net.Listener
	done chan error
}

// StartServer listens on cfg.Addr and serves the API until Stop.
func StartServer(cfg ServerConfig) (*Server, error) {
	if cfg.Token == "" && !loopback(cfg.Addr) {
		return nil, fmt.Errorf("management: %s is not a loopback address, so management.token is required", cfg.Addr)
	}
	handler, err := newHandler(cfg)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return nil, fmt.Errorf("management: listen: %w", err)
	}
	s := &Server{
		http: &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second},
		ln:   ln,
		done: make(chan error, 1),
	}
	go func() { s.done <- s.http.Serve(ln) }()
	cfg.Logger.Info("management: listening", "addr", ln.Addr().String())
	return s, nil
}

// Addr returns the address the server listens on.
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Stop shuts the server down gracefully within ctx.
func (s *Server) Stop(ctx context.Context) error {
	if err := s.http.Shutdown(ctx); err != nil {
		return fmt.Errorf("management: shutdown: %w", err)
	}
	if err := <-s.done; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("management: serve: %w", err)
	}
	return nil
}

func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func newHandler(cfg ServerConfig) (http.Handler, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "alive"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if cfg.Ready() {
			writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
			return
		}
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not ready"})
	})
	var signIn *signIn
	open := func(string) bool { return false }
	if cfg.PublicURL != "" {
		var err error
		if signIn, err = newSignIn(cfg.OIDC, cfg.PublicURL, cfg.CookieKey, cfg.Events); err != nil {
			return nil, err
		}
		open = signInRoutes
	}
	apiMux, _ := newAPI(cfg, signIn, false)
	mux.Handle("/api/", guard(cfg.Token, signIn, open, apiMux))
	mux.Handle("/", spa(cfg.Panel))
	return mux, nil
}

// Startup is the settings that stay in the config file.
type Startup struct {
	ConfigFile string            `json:"config_file" doc:"The config file's path."`
	DataDir    string            `json:"data_dir"`
	Management StartupManagement `json:"management"`
}

// StartupManagement is the file's management key.
type StartupManagement struct {
	Addr      string      `json:"addr" doc:"The address the management API listens on."`
	TokenSet  bool        `json:"token_set" doc:"Whether a bearer token is set; the token itself is not reported."`
	PublicURL string      `json:"public_url" doc:"Where the control panel is served; empty when sign-in is off."`
	OIDC      StartupOIDC `json:"oidc"`
}

// StartupOIDC is the file's management.oidc key.
type StartupOIDC struct {
	Issuer          string   `json:"issuer"`
	ClientID        string   `json:"client_id"`
	ClientSecretSet bool     `json:"client_secret_set" doc:"Whether the client secret is set; the secret itself is not reported."`
	Allow           []string `json:"allow" nullable:"false" doc:"The provider usernames that may use the panel."`
}

// trace is every record of one event, and its deliveries running now.
type trace struct {
	Records []Entry   `json:"records" nullable:"false"`
	Running []Running `json:"running" nullable:"false" doc:"Its deliveries running now; the event is finished when there are none."`
}

type tasksInput struct {
	Platform     string `query:"platform"`
	Conversation string `query:"conversation"`
	Outcome      string `query:"outcome" enum:"running,error,slow,degraded,ok" doc:"running, or the worst outcome among a task's records."`
	Text         string `query:"q" doc:"Text in the payload of any of a task's records."`
	Before       int64  `query:"before" minimum:"1" doc:"A task's cursor, for the tasks older than it."`
	Limit        int    `query:"limit" minimum:"1" maximum:"500" default:"50"`
}

func running(cfg ServerConfig) []Running {
	if cfg.Running == nil {
		return []Running{}
	}
	return cfg.Running()
}

// OpenAPI returns the API's OpenAPI document with every route, for clients
// to generate their types from.
func OpenAPI() ([]byte, error) {
	_, api := newAPI(ServerConfig{}, nil, true)
	data, err := json.MarshalIndent(api.OpenAPI(), "", "  ")
	if err != nil {
		return nil, fmt.Errorf("management: encode OpenAPI: %w", err)
	}
	return data, nil
}

// newAPI registers the routes cfg and signIn serve, or with every, all of
// them (for the document only).
func newAPI(cfg ServerConfig, signIn *signIn, every bool) (*http.ServeMux, huma.API) {
	apiMux := http.NewServeMux()
	config := huma.DefaultConfig("Ex-Otogi management API", cmp.Or(cfg.Version, "dev"))
	config.OpenAPIPath, config.SchemasPath, config.DocsPath = "/api/openapi", "/api/schemas", ""
	config.CreateHooks = nil // no $schema links in bodies
	config.Transformers = append(config.Transformers, withoutSecretValues)
	api := humago.New(apiMux, config)
	huma.Register(api, huma.Operation{OperationID: "get-status", Method: http.MethodGet, Path: "/api/status", Summary: "The process's health", Tags: []string{"Status"}},
		func(ctx context.Context, _ *struct{}) (*struct{ Body Status }, error) {
			s := cfg.Status(ctx)
			s.Running = running(cfg)
			return &struct{ Body Status }{s}, nil
		})
	huma.Register(api, huma.Operation{OperationID: "list-events", Method: http.MethodGet, Path: "/api/events", Summary: "Event log records, newest first", Tags: []string{"Event log"}},
		func(ctx context.Context, in *eventsInput) (*struct{ Body Page }, error) {
			if in.Before != 0 && in.After != 0 {
				return nil, huma.Error400BadRequest("before and after are exclusive")
			}
			page, err := cfg.Events.Query(ctx, Query{
				Kind: in.Kind, Component: in.Component, Event: in.Event, Platform: in.Platform, Account: in.Account, Conversation: in.Conversation,
				Outcome: in.Outcome, Text: in.Text, Since: in.Since, Until: in.Until, Before: in.Before, After: in.After, Limit: in.Limit,
			})
			if err != nil {
				return nil, problem(err)
			}
			return &struct{ Body Page }{page}, nil
		})
	huma.Register(api, huma.Operation{OperationID: "get-trace", Method: http.MethodGet, Path: "/api/events/{id}/trace", Summary: "Every record of one event, in order", Tags: []string{"Event log"}},
		func(ctx context.Context, in *struct {
			ID string `path:"id" doc:"The event ID."`
		},
		) (*struct {
			Body trace
		}, error,
		) {
			entries, err := cfg.Events.Trace(ctx, in.ID)
			if err != nil {
				return nil, problem(err)
			}
			out := &struct{ Body trace }{trace{Records: entries, Running: []Running{}}}
			for _, r := range running(cfg) {
				if r.Event == in.ID {
					out.Body.Running = append(out.Body.Running, r)
				}
			}
			return out, nil
		})
	huma.Register(api, huma.Operation{OperationID: "list-tasks", Method: http.MethodGet, Path: "/api/tasks", Summary: "Events modules did something about, newest first, each with its records taken together", Tags: []string{"Event log"}},
		func(ctx context.Context, in *tasksInput) (*struct{ Body TaskPage }, error) {
			page, err := cfg.Events.Tasks(ctx, TaskQuery{
				Platform: in.Platform, Conversation: in.Conversation, Outcome: in.Outcome, Text: in.Text, Before: in.Before, Limit: in.Limit,
			}, running(cfg))
			if err != nil {
				return nil, problem(err)
			}
			return &struct{ Body TaskPage }{page}, nil
		})
	huma.Register(api, huma.Operation{OperationID: "shutdown", Method: http.MethodPost, Path: "/api/shutdown", Summary: "Shut the process down gracefully", DefaultStatus: http.StatusAccepted, Tags: []string{"Status"}},
		func(context.Context, *struct{}) (*struct{}, error) {
			cfg.Shutdown()
			return nil, nil
		})
	huma.Register(api, huma.Operation{OperationID: "restart", Method: http.MethodPost, Path: "/api/restart", Summary: "Shut the process down gracefully, to be started again",
		Description: "Stops as POST /api/shutdown does, and the process exits with code 75, which a supervisor that restarts it on a non-zero exit answers by starting it. The settings that apply on restart take effect then. The process.state records of the stop name who asked.", DefaultStatus: http.StatusAccepted, Tags: []string{"Status"}},
		func(ctx context.Context, _ *struct{}) (*struct{}, error) {
			cfg.Restart(caller(ctx))
			return nil, nil
		})
	huma.Register(api, huma.Operation{OperationID: "get-startup-settings", Method: http.MethodGet, Path: "/api/system/startup", Summary: "The settings read from the config file when the process starts",
		Description: "What stays in the config file, as the running process read it, to be changed there and applied by a restart. Secrets are reported as set or not.", Tags: []string{"System"}},
		func(context.Context, *struct{}) (*struct{ Body Startup }, error) {
			return &struct{ Body Startup }{Startup{
				ConfigFile: cfg.ConfigFile, DataDir: cfg.DataDir,
				Management: StartupManagement{
					Addr: cfg.Addr, TokenSet: cfg.Token != "", PublicURL: cfg.PublicURL,
					OIDC: StartupOIDC{Issuer: cfg.OIDC.Issuer, ClientID: cfg.OIDC.ClientID, ClientSecretSet: cfg.OIDC.ClientSecret != "", Allow: append([]string{}, cfg.OIDC.Allow...)},
				},
			}}, nil
		})
	if cfg.Modules != nil || every {
		registerModules(api, cfg.Modules)
		registerAllowlists(api, cfg.Modules, cfg.Events)
		registerChats(api, cfg.Modules, cfg.Events, cfg.Media, cfg.Describer)
	}
	if cfg.System != nil || every {
		registerSystem(api, cfg.System)
	}
	if cfg.Stickers != nil || every {
		registerStickers(api, cfg.Stickers)
	}
	if cfg.Memory != nil || every {
		registerMemory(api, cfg.Events, cfg.Memory)
	}
	if cfg.Secrets != nil || every {
		registerSecrets(api, cfg.Secrets)
	}
	if cfg.TelegramLogins != nil || every {
		registerTelegramLogins(api, cfg.TelegramLogins)
	}
	if signIn != nil || every {
		registerSignIn(api, signIn)
	}
	return apiMux, api
}

// eventsInput filters and pages event log records.
type eventsInput struct {
	Kind         string    `query:"kind"`
	Component    string    `query:"component"`
	Event        string    `query:"event"`
	Platform     string    `query:"platform"`
	Account      string    `query:"account"`
	Conversation string    `query:"conversation"`
	Outcome      string    `query:"outcome"`
	Text         string    `query:"q" doc:"Text in the payload."`
	Since        time.Time `query:"since"`
	Until        time.Time `query:"until"`
	Before       int64     `query:"before" minimum:"1" doc:"Records older than this record ID."`
	After        int64     `query:"after" minimum:"1" doc:"Records newer than this record ID, to poll."`
	Limit        int       `query:"limit" minimum:"1" maximum:"500" default:"100"`
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // the client is gone if this fails
}
