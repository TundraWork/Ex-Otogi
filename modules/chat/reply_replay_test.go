package chat

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/TundraWork/Ex-Otogi/internal/adapter/gemini"
	"github.com/TundraWork/Ex-Otogi/internal/adapter/openai"
	"github.com/TundraWork/Ex-Otogi/pkg/decision"
	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	mediasvc "github.com/TundraWork/Ex-Otogi/pkg/media"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// replyScene is one reply of a live agent, to replay: the chat before it,
// the messages that called the agent and how, the descriptions of their
// media, what the judgments it saw answered, and what it sent then.
type replyScene struct {
	ID        int64                           `json:"id"`
	Trigger   string                          `json:"trigger"`
	Profile   string                          `json:"profile"`
	History   []otogi.Event                   `json:"history"`
	Batch     []otogi.Event                   `json:"batch"`
	Described map[string]mediasvc.Description `json:"described"` // by the media's URL
	Answers   map[string]float64              `json:"answers"`   // by the kind of question, such as lookup
	Original  json.RawMessage                 `json:"original"`
}

// toolCall is a function the agent called, from its chat.tool record.
type toolCall struct {
	Function string `json:"function"`
	Outcome  string `json:"outcome"`
}

// replyResult is what the agent did in a replayed scene.
type replyResult struct {
	ID       int64            `json:"id"`
	Trigger  string           `json:"trigger"`
	Model    string           `json:"model"`
	Sent     []string         `json:"sent"`               // the text of each message sent
	Stickers []int            `json:"stickers,omitempty"` // the stickers sent, by number
	Tools    []toolCall       `json:"tools,omitempty"`    // the functions it called, in order
	Builtins []string         `json:"builtins,omitempty"` // the provider's own tools it used, such as google_search
	Reply    any              `json:"reply,omitempty"`    // the chat.reply record
	Requests []map[string]any `json:"requests,omitempty"` // each llm record, without the system prompt and the tools declared: what the model was asked and answered
	Records  []string         `json:"records"`            // the kinds of every record written
	Error    string           `json:"error,omitempty"`
	TookMS   int64            `json:"took_ms"` // from the first message to the end, as the chat saw it
	// RequestsMS is how long the model's requests took, on the real clock.
	RequestsMS int64           `json:"requests_ms"`
	Original   json.RawMessage `json:"original"`
}

// TestReplayReplies replays a live agent's replies, scene by scene, through
// the module as it runs, with a real model: the chat before each reply is in
// the transcript, the messages that called the agent are handled at their
// times, and the model is asked with the agent's settings, tools and all,
// until it is done. The judgments are not: each answers as the reply was
// triggered (the trigger's question yes, the others no) or as recorded
// then (lookup, covered, answered, retracted), and "done" says the sender
// is done. Media read as described then; stickers are the kept ones, their
// pictures a dot; the tools of other modules are declared as they were and
// fail when called, saying the replay does not have them.
//
// Each scene runs on virtual time, as TestReplayTimed does: the module's
// waits (for the sender to finish, for the chat to pause) take no real time,
// and requests to the model run outside the bubble, the clock moving on by
// what they took. Scenes run in parallel, as many at once as go test's
// -parallel allows; the results are written in the scenes' order.
//
// Real chats stay out of the repository: it runs only when
// OTOGI_CHAT_REPLIES names a local JSON Lines file of replyScene, with
// settings.json (the chat module's settings), stickers.json, and
// tools.json beside it, and OTOGI_CHAT_REPLIES_KEY is set:
//
//	OTOGI_CHAT_REPLIES=scenes.jsonl OTOGI_CHAT_REPLIES_KEY=... OTOGI_CHAT_REPLIES_MODEL=gemini-4-hydrogen \
//	  OTOGI_CHAT_REPLIES_THINKING=low OTOGI_CHAT_REPLIES_OUT=out.jsonl go test -run ReplayReplies -v -timeout 2h ./modules/chat
//
// OTOGI_CHAT_REPLIES_KIND is gemini (default) or openai, with
// OTOGI_CHAT_REPLIES_BASE_URL for an OpenAI-compatible service;
// OTOGI_CHAT_REPLIES_ONLY, comma-separated scene IDs to replay;
// OTOGI_CHAT_REPLIES_REALTIME=1 replays on the real clock instead, one scene
// at a time, to compare.
func TestReplayReplies(t *testing.T) {
	file, key := os.Getenv("OTOGI_CHAT_REPLIES"), os.Getenv("OTOGI_CHAT_REPLIES_KEY")
	if file == "" || key == "" {
		t.Skip("OTOGI_CHAT_REPLIES or OTOGI_CHAT_REPLIES_KEY is not set")
	}
	dir := filepath.Dir(file)
	var c Config
	readJSON(t, filepath.Join(dir, "settings.json"), &c)
	var stickers []mediasvc.Sticker
	readJSON(t, filepath.Join(dir, "stickers.json"), &stickers)
	var tools map[otogi.ModuleID][]llm.Function
	readJSON(t, filepath.Join(dir, "tools.json"), &tools)
	scenes := readScenes(t, file)
	if only := os.Getenv("OTOGI_CHAT_REPLIES_ONLY"); only != "" {
		ids := strings.Split(only, ",")
		scenes = slices.DeleteFunc(scenes, func(s replyScene) bool { return !slices.Contains(ids, fmt.Sprint(s.ID)) })
	}
	var out *os.File
	if path := os.Getenv("OTOGI_CHAT_REPLIES_OUT"); path != "" {
		var err error
		if out, err = os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = out.Close() }()
	}
	realtime := os.Getenv("OTOGI_CHAT_REPLIES_REALTIME") == "1"
	results := make([]replyResult, len(scenes))
	t.Run("scenes", func(t *testing.T) {
		for i, s := range scenes {
			t.Run(fmt.Sprint(s.ID), func(t *testing.T) {
				if !realtime {
					t.Parallel()
				}
				r := replayScene(t, c, s, stickers, tools, key, realtime)
				failed := ""
				if r.Error != "" {
					failed = ", error " + r.Error
				}
				t.Logf("scene %d (%s): %d sent, stickers %v, tools %v, built-in %v, %dms (%dms of requests)%s", s.ID, s.Trigger, len(r.Sent), r.Stickers, r.Tools, r.Builtins, r.TookMS, r.RequestsMS, failed)
				results[i] = r
			})
		}
	})
	if out == nil {
		return
	}
	for _, r := range results {
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := out.Write(append(line, '\n')); err != nil {
			t.Fatal(err)
		}
	}
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func readScenes(t *testing.T, file string) []replyScene {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []replyScene
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		var s replyScene
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			t.Fatalf("scene %d: %v", len(out)+1, err)
		}
		out = append(out, s)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// replayProvider is the model replies are asked of, recording to rec.
func replayProvider(t *testing.T, key string, rec otogi.Recorder) llm.Provider {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	var (
		p   llm.Provider
		err error
	)
	switch kind := cmp.Or(os.Getenv("OTOGI_CHAT_REPLIES_KIND"), "gemini"); kind {
	case "gemini":
		p, err = gemini.New(gemini.Config{Name: "replay", APIKey: key, BaseURL: os.Getenv("OTOGI_CHAT_REPLIES_BASE_URL"), Recorder: rec, Logger: log})
	case "openai":
		p, err = openai.New(openai.Config{Name: "replay", BaseURL: os.Getenv("OTOGI_CHAT_REPLIES_BASE_URL"), APIKey: key, Recorder: rec, Logger: log})
	default:
		t.Fatalf("OTOGI_CHAT_REPLIES_KIND %q: want gemini or openai", kind)
	}
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// replayRecorder keeps the provider's records of one scene.
type replayRecorder struct {
	mu      sync.Mutex
	records []otogi.Record
}

func (r *replayRecorder) Record(_ context.Context, rec otogi.Record) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, rec)
}

// replayScene replays one scene with a module of its own, on virtual time
// unless realtime.
func replayScene(t *testing.T, c Config, s replyScene, stickers []mediasvc.Sticker, tools map[otogi.ModuleID][]llm.Function, key string, realtime bool) replyResult {
	t.Helper()
	res := replyResult{ID: s.ID, Trigger: s.Trigger, Original: s.Original, Sent: []string{}}
	i := slices.IndexFunc(c.Profiles, func(p ProfileConfig) bool { return p.Name == s.Profile })
	if i < 0 || len(s.Batch) == 0 {
		res.Error = fmt.Sprintf("no profile %q, or no messages", s.Profile)
		return res
	}
	// The agent asks the replayed model; the others are left out.
	p := c.Profiles[i]
	p.Provider, p.Model = "replay", cmp.Or(os.Getenv("OTOGI_CHAT_REPLIES_MODEL"), p.Model)
	if v, ok := os.LookupEnv("OTOGI_CHAT_REPLIES_THINKING"); ok {
		p.Thinking = v
	}
	if p.Memory != nil {
		// A copy: the scenes run at once, and c is theirs alike.
		memory := *p.Memory
		memory.Provider, memory.Model = "replay", p.Model
		p.Memory = &memory
	}
	c.Profiles = []ProfileConfig{p}
	res.Model = p.Model

	// The model, its recorder, and the goroutine its requests run on are
	// made outside the bubble.
	rec := &replayRecorder{}
	provider := replayProvider(t, key, rec)
	var o *offBubble
	if !realtime {
		o = newOffBubble(t)
	}
	run := func(t *testing.T) { replayIn(t, c, p, s, stickers, tools, offProvider{o, provider}, rec, &res) }
	if realtime {
		run(t)
	} else {
		synctest.Test(t, run)
	}
	return res
}

// replayIn replays s with a harness of its own, asking provider, and fills
// in res.
func replayIn(t *testing.T, c Config, p ProfileConfig, s replyScene, stickers []mediasvc.Sticker, tools map[otogi.ModuleID][]llm.Function, provider llm.Provider, rec *replayRecorder, res *replyResult) {
	t.Helper()
	pics := &sceneStickers{list: stickers}
	services := map[string]any{
		decision.Service:         sceneDecider{trigger: s.Trigger, answers: s.Answers},
		mediasvc.Service:         sceneDescriber{described: s.Described},
		mediasvc.StickersService: mediasvc.Stickers(pics),
	}
	for module, fs := range tools {
		services[llm.ToolsService(module)] = unavailableTools(fs)
	}
	h := newHarnessConfig(t, services, c)
	for _, pr := range h.m.profiles {
		pr.provider = provider
		if pr.memory != nil {
			pr.memory.provider = provider
			pr.memory.recaller.provider = provider
		}
	}
	chat := s.Batch[0].ChatKey()
	h.host.lists[[2]string{p.Name, chat}] = "replay"
	for _, module := range c.Tools {
		h.host.lists[[2]string{"tools:" + string(module), chat}] = "replay"
	}
	// The module reads the chat's time, from the first message that called
	// the agent on.
	base, start := s.Batch[0].OccurredAt, time.Now()
	h.m.now = func() time.Time { return base.Add(time.Since(start)) }

	ctx := context.Background()
	for j, e := range s.History {
		h.historyEvent(t, p.Name, "history", e, j)
	}
	timeout := h.m.Descriptor().Timeout
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []string
	for _, e := range s.Batch {
		if wait := e.OccurredAt.Sub(h.m.now()); wait > 0 {
			time.Sleep(wait) // no time at all on virtual time
		}
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			if err := h.m.Handle(ctx, e, invocation{h: h}); err != nil {
				mu.Lock()
				errs = append(errs, err.Error())
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	res.TookMS = time.Since(start).Milliseconds()
	res.Error = strings.Join(errs, "; ")

	h.mu.Lock()
	for _, st := range h.streams {
		if text := st.final.PlainText(); text != "" {
			res.Sent = append(res.Sent, text)
		}
	}
	for _, se := range h.sends {
		if text := se.msg.PlainText(); text != "" {
			res.Sent = append(res.Sent, text)
		}
	}
	h.mu.Unlock()
	// What was sent and called is read from the module's records: a sticker
	// it sent (examine_media looks at stickers too, without sending them),
	// and each function call with its outcome, whichever the provider.
	h.host.mu.Lock()
	for _, r := range h.host.records {
		res.Records = append(res.Records, r.Kind)
		payload, _ := r.Payload.(map[string]any)
		switch r.Kind {
		case "chat.reply":
			res.Reply = r.Payload
			if st, ok := payload["sticker"].(*sentSticker); ok && st.Ref != "" {
				res.Stickers = append(res.Stickers, st.ID)
			}
		case "chat.tool":
			name, _ := payload["function"].(string)
			res.Tools = append(res.Tools, toolCall{Function: name, Outcome: r.Outcome})
		}
	}
	h.host.mu.Unlock()
	rec.mu.Lock()
	for _, r := range rec.records {
		payload, _ := r.Payload.(map[string]any)
		kept := map[string]any{"kind": r.Kind, "outcome": r.Outcome, "duration_ms": r.Duration.Milliseconds()}
		res.RequestsMS += r.Duration.Milliseconds()
		for k, v := range payload {
			if k != "system" && k != "tools" {
				kept[k] = v
			}
		}
		res.Requests = append(res.Requests, kept)
		res.Builtins = append(res.Builtins, builtinCalls(payload["output"])...)
	}
	rec.mu.Unlock()
}

// builtinCalls lists the provider's own tools a request used, from the
// steps of its output as a Gemini record has them: google_search_call and
// the like, function calls left out.
func builtinCalls(output any) []string {
	data, err := json.Marshal(output)
	if err != nil {
		return nil
	}
	var steps []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(data, &steps) != nil {
		return nil
	}
	var out []string
	for _, st := range steps {
		if name, ok := strings.CutSuffix(st.Type, "_call"); ok && name != "function" {
			out = append(out, name)
		}
	}
	return out
}

// sceneDecider answers as the scene's reply was triggered: the trigger's
// question yes and the other triggers' no, the sender done and the agent
// still wanting to speak, and the rest as the scene recorded them, else no.
type sceneDecider struct {
	trigger string
	answers map[string]float64
}

func (d sceneDecider) Decide(_ context.Context, req decision.Request) (decision.Answers, error) {
	yes := func(b bool) float64 {
		if b {
			return 0.99
		}
		return 0.01
	}
	out := decision.Answers{}
	for id := range req.Questions {
		switch kind, _, _ := strings.Cut(id, "."); kind {
		case "wake":
			out[id] = yes(d.trigger == "decision")
		case "follow", "chime":
			out[id] = yes(d.trigger == kind)
		case "done", "still":
			out[id] = 0.99
		default:
			out[id] = cmp.Or(d.answers[kind], 0.01)
		}
	}
	return out, nil
}

// sceneDescriber gives the descriptions the scene kept, by the media's URL.
type sceneDescriber struct {
	described map[string]mediasvc.Description
}

func (d sceneDescriber) find(m otogi.Media) (mediasvc.Description, bool) {
	desc, ok := d.described[m.Source.URL]
	if ok && desc.ID == "" && desc.Sticker == 0 {
		sum := sha256.Sum256([]byte(m.Source.URL))
		desc.ID = hex.EncodeToString(sum[:])[:6]
	}
	return desc, ok
}

func (d sceneDescriber) Describe(_ context.Context, _ otogi.Destination, m otogi.Media) (mediasvc.Description, error) {
	if desc, ok := d.find(m); ok {
		return desc, nil
	}
	return mediasvc.Description{}, mediasvc.ErrNotDescribed
}

func (d sceneDescriber) Lookup(_ context.Context, _ otogi.Destination, m otogi.Media) (mediasvc.Description, bool, error) {
	desc, ok := d.find(m)
	return desc, ok, nil
}

func (sceneDescriber) Examine(context.Context, otogi.Destination, otogi.Media, string) (string, error) {
	return "", fmt.Errorf("replay: the picture is no longer at hand: %w", mediasvc.ErrNotKept)
}

func (sceneDescriber) Original(context.Context, otogi.Destination, otogi.Media) (otogi.Media, error) {
	return otogi.Media{}, mediasvc.ErrNotKept
}

// sceneStickers are the kept stickers, each a dot.
type sceneStickers struct {
	list []mediasvc.Sticker
}

func (s *sceneStickers) List(context.Context) ([]mediasvc.Sticker, error) {
	return slices.Clone(s.list), nil
}

func (s *sceneStickers) Picture(_ context.Context, id int) (otogi.Media, mediasvc.Sticker, error) {
	i := slices.IndexFunc(s.list, func(st mediasvc.Sticker) bool { return st.ID == id })
	if i < 0 {
		return otogi.Media{}, mediasvc.Sticker{}, mediasvc.ErrNoSticker
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		return otogi.Media{}, mediasvc.Sticker{}, err
	}
	sum := sha256.Sum256(buf.Bytes())
	return otogi.Media{
		Role: otogi.MediaImage, MediaType: "image/png",
		Source: otogi.MediaSource{Kind: otogi.MediaSourceInline, Inline: buf.Bytes()},
		Hashes: []otogi.MediaHash{{Algorithm: "sha256", Value: sum[:]}},
	}, s.list[i], nil
}

// unavailableTools declares fs as a module would, each failing when called.
func unavailableTools(fs []llm.Function) []llm.Tool {
	out := make([]llm.Tool, len(fs))
	for i, f := range fs {
		out[i] = llm.NewTool(f, func(context.Context, otogi.Event, json.RawMessage) (any, error) {
			return nil, errors.New("this tool is not available right now")
		})
	}
	return out
}
