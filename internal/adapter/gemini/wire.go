package gemini

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/markdown"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// exchange is one HTTP request of a call, as the transport saw it: enough
// to tell where time went (the network, the server's first byte, or the
// stream) and to match the request in the provider's own logs. Durations
// count from the request's start. Request headers are left out: they carry
// the API key.
type exchange struct {
	Request    string      `json:"request"` // method and URL
	Started    time.Time   `json:"started"` // wall clock, to match the provider's logs
	Status     int         `json:"status,omitempty"`
	Proto      string      `json:"proto,omitempty"`
	Remote     string      `json:"remote,omitempty"`   // the server's address
	Reused     bool        `json:"reused"`             // a pooled connection
	IdleFor    string      `json:"idle_for,omitempty"` // how long it sat in the pool
	DNS        string      `json:"dns,omitempty"`
	Connected  string      `json:"connected,omitempty"`
	TLS        string      `json:"tls,omitempty"`
	Sent       string      `json:"sent,omitempty"`      // the request fully written
	Duration   string      `json:"duration"`            // until the response headers
	Headers    http.Header `json:"headers,omitempty"`   // the response's
	BodyDone   string      `json:"body_done,omitempty"` // until the body ended or was closed
	BodyBytes  int64       `json:"body_bytes"`
	BodyError  string      `json:"body_error,omitempty"`
	Error      string      `json:"error,omitempty"`       // a transport failure
	Body       string      `json:"body,omitempty"`        // the full body of a non-2xx response
	RetryAfter string      `json:"retry_after,omitempty"` // the Retry-After header
	Wait       string      `json:"wait,omitempty"`        // waited before the next attempt
}

// exchanges are a call's HTTP requests: retry attempts and continuation hops.
type exchanges struct {
	mu   sync.Mutex
	list []*exchange
}

type exchangesKey struct{}

// since is the time since started, to the millisecond.
func since(started time.Time) string { return time.Since(started).Round(time.Millisecond).String() }

// transport keeps each exchange of a call, found through the request's
// context, so errors and retries are decided on what the wire said, and the
// record shows it in full.
type transport struct{ base http.RoundTripper }

func (t transport) RoundTrip(req *http.Request) (*http.Response, error) {
	log, _ := req.Context().Value(exchangesKey{}).(*exchanges)
	if log == nil {
		return t.base.RoundTrip(req)
	}
	started := time.Now()
	x := &exchange{Request: req.Method + " " + req.URL.String(), Started: started}
	set := func(f func()) {
		log.mu.Lock()
		defer log.mu.Unlock()
		f()
	}
	set(func() { log.list = append(log.list, x) })
	trace := &httptrace.ClientTrace{
		DNSDone: func(httptrace.DNSDoneInfo) { set(func() { x.DNS = since(started) }) },
		ConnectDone: func(_, addr string, err error) {
			set(func() {
				x.Connected = since(started)
				if err == nil {
					x.Remote = addr
				}
			})
		},
		TLSHandshakeDone: func(tls.ConnectionState, error) { set(func() { x.TLS = since(started) }) },
		GotConn: func(info httptrace.GotConnInfo) {
			set(func() {
				x.Reused = info.Reused
				if info.WasIdle {
					x.IdleFor = info.IdleTime.Round(time.Millisecond).String()
				}
				if x.Remote == "" && info.Conn != nil {
					x.Remote = info.Conn.RemoteAddr().String()
				}
			})
		},
		WroteRequest: func(httptrace.WroteRequestInfo) { set(func() { x.Sent = since(started) }) },
	}
	resp, err := t.base.RoundTrip(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	set(func() { x.Duration = since(started) })
	if err != nil {
		set(func() { x.Error = err.Error() })
		return resp, err
	}
	set(func() {
		x.Status, x.Proto, x.Headers = resp.StatusCode, resp.Proto, resp.Header.Clone()
		x.RetryAfter = resp.Header.Get("Retry-After")
	})
	if resp.StatusCode >= 300 {
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(body))
		set(func() {
			x.Body, x.BodyBytes, x.BodyDone = string(body), int64(len(body)), since(started)
			if readErr != nil {
				x.Error = "read body: " + readErr.Error()
			}
		})
		return resp, nil
	}
	resp.Body = &timedBody{ReadCloser: resp.Body, set: set, x: x, started: started}
	return resp, nil
}

// timedBody notes how long a response body took to arrive, how much came,
// and how it ended.
type timedBody struct {
	io.ReadCloser
	set     func(func())
	x       *exchange
	started time.Time
	n       int64
	once    sync.Once
}

func (b *timedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.set(func() { b.n += int64(n) })
	if err != nil {
		b.finish(err)
	}
	return n, err
}

func (b *timedBody) Close() error {
	b.finish(nil)
	return b.ReadCloser.Close()
}

func (b *timedBody) finish(err error) {
	b.once.Do(func() {
		b.set(func() {
			b.x.BodyDone, b.x.BodyBytes = since(b.started), b.n
			if err != nil && !errors.Is(err, io.EOF) {
				b.x.BodyError = err.Error()
			}
		})
	})
}

func (e *exchanges) last() (exchange, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.list) == 0 {
		return exchange{}, false
	}
	return *e.list[len(e.list)-1], true
}

func (e *exchanges) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.list)
}

// waited notes the delay before the next attempt.
func (e *exchanges) waited(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.list) > 0 {
		e.list[len(e.list)-1].Wait = d.String()
	}
}

func (e *exchanges) all() []exchange {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]exchange, len(e.list))
	for i, x := range e.list {
		out[i] = *x
	}
	return out
}

// retryable says whether a failed attempt is worth another, judged by its
// last exchange, and how long the server asked to wait. A daily quota is not
// worth retrying today.
func (e *exchanges) retryable() (bool, time.Duration) {
	x, ok := e.last()
	switch {
	case !ok || x.Status < 300:
		return true, 0 // no answer, or the stream broke after a good start
	case x.Status != http.StatusRequestTimeout && x.Status != http.StatusTooManyRequests && x.Status < 500:
		return false, 0
	case strings.Contains(x.Body, "PerDay"):
		return false, 0
	}
	if seconds, err := strconv.Atoi(x.RetryAfter); err == nil {
		return true, time.Duration(seconds) * time.Second
	}
	return true, retryDelay(x.Body)
}

// retryDelay finds a google.rpc.RetryInfo retryDelay, such as "7s", in an
// error body.
func retryDelay(body string) time.Duration {
	var v any
	if json.Unmarshal([]byte(body), &v) != nil {
		return 0
	}
	var find func(any) time.Duration
	find = func(v any) time.Duration {
		switch v := v.(type) {
		case map[string]any:
			if s, ok := v["retryDelay"].(string); ok {
				if d, err := time.ParseDuration(s); err == nil {
					return d
				}
			}
			for _, x := range v {
				if d := find(x); d > 0 {
					return d
				}
			}
		case []any:
			for _, x := range v {
				if d := find(x); d > 0 {
					return d
				}
			}
		}
		return 0
	}
	return find(v)
}

// failure is the error for a request or stream that failed, from what the
// wire said: the SDK's own error text redacts response bodies.
func (e *exchanges) failure(ctx context.Context, provider string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("gemini: %w", ctx.Err())
	}
	x, ok := e.last()
	if !ok || x.Status < 300 {
		return fmt.Errorf("gemini: %w: %w", otogi.ErrUnavailable, err)
	}
	if reason := blockReason(x); reason != "" {
		return &blockedError{reason: reason}
	}
	kind := otogi.ErrInvalid
	if x.Status == http.StatusRequestTimeout || x.Status == http.StatusTooManyRequests || x.Status >= 500 {
		kind = otogi.ErrUnavailable
	}
	return &llm.HTTPError{Provider: "gemini " + provider, Status: x.Status, Message: x.Body, Kind: kind}
}

// blockedError is a prompt or reply the API refused to serve, such as
// {"error": {"code": "image_recitation", ...}}. Generate reports it as
// llm.FinishBlocked, not as an error.
type blockedError struct{ reason string }

func (e *blockedError) Error() string { return "gemini: blocked: " + e.reason }

// blockWords mark an error code that names a block rather than a fault.
var blockWords = []string{"recitation", "safety", "prohibited", "blocklist", "spii", "blocked"}

// blockReason is "<code>: <message>" when a 400 names a block.
func blockReason(x exchange) string {
	if x.Status != http.StatusBadRequest {
		return ""
	}
	var body struct {
		Error struct {
			Code    any    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(x.Body), &body) != nil {
		return ""
	}
	code, _ := body.Error.Code.(string)
	for _, w := range blockWords {
		if strings.Contains(strings.ToLower(code), w) {
			return code + ": " + body.Error.Message
		}
	}
	return ""
}

// inputSteps converts turns to Interactions input steps. A model turn the
// provider named provider made is resent exactly as it was received.
func inputSteps(turns []llm.Turn, provider string) ([]json.RawMessage, error) {
	var out []json.RawMessage
	for i, t := range turns {
		if t.Role == llm.RoleModel && t.Native != nil && t.Native.Provider == provider {
			var steps []json.RawMessage
			if err := json.Unmarshal(t.Native.Data, &steps); err != nil {
				return nil, fmt.Errorf("gemini: turn %d: native steps: %w: %w", i, otogi.ErrInvalid, err)
			}
			out = append(out, steps...)
			continue
		}
		steps, err := turnSteps(t)
		if err != nil {
			return nil, fmt.Errorf("gemini: turn %d: %w", i, err)
		}
		for _, s := range steps {
			step, err := json.Marshal(s)
			if err != nil {
				return nil, fmt.Errorf("gemini: turn %d: %w", i, err)
			}
			out = append(out, step)
		}
	}
	return out, nil
}

// turnSteps converts a turn that has no Native steps of ours.
func turnSteps(t llm.Turn) ([]map[string]any, error) {
	var steps []map[string]any
	if t.Role == llm.RoleTool {
		for _, r := range t.Results {
			step := map[string]any{"type": "function_result", "call_id": r.CallID, "name": r.Name, "result": string(r.Output)}
			if r.Error != "" {
				step["result"], step["is_error"] = r.Error, true
			}
			steps = append(steps, step)
		}
		return steps, nil
	}
	blocks, err := contentBlocks(t.Content)
	if err != nil {
		return nil, err
	}
	kind := "user_input"
	if t.Role == llm.RoleModel {
		kind = "model_output"
	}
	if len(blocks) > 0 || len(t.Calls) == 0 {
		steps = append(steps, map[string]any{"type": kind, "content": blocks})
	}
	for _, c := range t.Calls {
		args := map[string]any{}
		if len(c.Args) > 0 {
			if err := json.Unmarshal(c.Args, &args); err != nil {
				return nil, fmt.Errorf("call %s arguments: %w: %w", c.Name, otogi.ErrInvalid, err)
			}
		}
		steps = append(steps, map[string]any{"type": "function_call", "id": c.ID, "name": c.Name, "arguments": args})
	}
	return steps, nil
}

// contentBlocks converts a message: text as Markdown, media and files as
// inline data of their kind.
func contentBlocks(msg otogi.Message) ([]map[string]any, error) {
	var blocks []map[string]any
	for _, p := range msg.Parts {
		switch p.Kind {
		case otogi.PartText:
			if text := markdown.Format(p.Text, p.Annotations); text != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": text})
			}
		case otogi.PartMedia, otogi.PartFile:
			if p.Media == nil || p.Media.Source.Kind != otogi.MediaSourceInline {
				return nil, fmt.Errorf("media part %q is not inline (see llm.Inline): %w", p.ID, otogi.ErrInvalid)
			}
			data := p.Media.Source.Inline
			mime := p.Media.MediaType
			if mime == "" {
				mime, _, _ = strings.Cut(http.DetectContentType(data), ";")
			}
			kind := "document"
			for _, k := range []string{"image", "audio", "video"} {
				if strings.HasPrefix(mime, k+"/") {
					kind = k
				}
			}
			blocks = append(blocks, map[string]any{"type": kind, "data": base64.StdEncoding.EncodeToString(data), "mime_type": mime})
		default:
			return nil, fmt.Errorf("%s part %q: %w", p.Kind, p.ID, otogi.ErrUnsupported)
		}
	}
	return blocks, nil
}

// digestMedia is v's JSON form with the data of every media block, and every
// thought signature, replaced by its size and SHA-256, for records: a
// conversation's images and signatures (opaque tokens, often hundreds of
// kilobytes on image turns) are resent on every call, and their bytes stay
// in the platform and the caller's history.
func digestMedia(v any) any {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("unencodable: %v", err)
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		return fmt.Sprintf("undecodable: %v", err)
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for _, field := range []string{"data", "signature"} {
				if encoded, ok := v[field].(string); ok {
					if raw, err := base64.StdEncoding.DecodeString(encoded); err == nil {
						sum := sha256.Sum256(raw)
						v[field] = map[string]any{"size": len(raw), "sha256": fmt.Sprintf("%x", sum)}
					}
				}
			}
			for _, x := range v {
				walk(x)
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(out)
	return out
}

func sha256Hash(data []byte) otogi.MediaHash {
	sum := sha256.Sum256(data)
	return otogi.MediaHash{Algorithm: "sha256", Value: sum[:]}
}
