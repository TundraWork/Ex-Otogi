package chat

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// searchingProfile is an agent whose provider has no search: two steps,
// "free" then "paid", answer its web_search and url_context.
func searchingProfile(name string) ProfileConfig {
	return ProfileConfig{
		Name: name, Keywords: []string{name}, Provider: name, Model: "m",
		Tools:  []string{llm.BuiltinWebSearch, llm.BuiltinURLContext, llm.BuiltinCodeExecution},
		Search: &SearchConfig{Steps: []SearchStep{{Provider: "free", Model: "g"}, {Provider: "paid", Model: "g2", Thinking: "minimal"}}},
	}
}

// calling is the model calling the function name with args.
func calling(name string, args map[string]string) llm.Response {
	data, _ := json.Marshal(args)
	return llm.Response{Turn: llm.Turn{Role: llm.RoleModel, Calls: []llm.Call{{ID: "x", Name: name, Args: data}}}, Finish: llm.FinishToolCalls}
}

// grounded is an answer citing sources.
func grounded(text string, sources ...llm.Source) llm.Response {
	r := answer(text)
	r.Sources = sources
	return r
}

// builtinsOf are the built-in tools req offers.
func builtinsOf(req llm.Request) []string {
	var out []string
	for _, t := range req.Tools {
		if t.Builtin != "" {
			out = append(out, t.Builtin)
		}
	}
	return out
}

// An agent with search is offered web_search and read_page as functions,
// not the built-ins; its web_search goes to the first step that answers,
// with the built-in search, and the pages that answer cites end the reply.
func TestSearchStepsSearchForTheAgent(t *testing.T) {
	t.Parallel()
	h := newHarness(t, searchingProfile("luna"))
	h.llm["free"].errs = []error{errors.New("free: HTTP 503: busy")}
	weather := llm.Source{Title: "weather.example", URL: "https://weather.example/tokyo"}
	h.llm["paid"].responses = []llm.Response{grounded("Rain in Tokyo tomorrow.", weather)}
	h.llm["luna"].responses = []llm.Response{calling(searchTool, map[string]string{"query": "Tokyo weather tomorrow"}), answer("It'll rain.")}

	h.mustHandle(h.message("Alice", "luna will it rain tomorrow?"))
	first := h.llm["luna"].requests[0]
	if got := builtinsOf(first); len(got) != 1 || got[0] != llm.BuiltinCodeExecution {
		t.Errorf("built-ins sent %v, want code_execution only", got)
	}
	if !offers(first, searchTool) || !offers(first, readPageTool) {
		t.Errorf("functions offered %+v", first.Tools)
	}
	for _, name := range []string{"free", "paid"} {
		reqs := h.llm[name].requests
		if len(reqs) != 1 {
			t.Fatalf("%s: %d requests", name, len(reqs))
		}
		r := reqs[0]
		if got := builtinsOf(r); len(got) != 1 || got[0] != llm.BuiltinWebSearch || r.System != searchSystem || lastUserText(r) != "Tokyo weather tomorrow" {
			t.Errorf("%s: request %+v", name, r)
		}
	}
	if r := h.llm["paid"].requests[0]; r.Model != "g2" || r.Thinking != "minimal" {
		t.Errorf("paid step: model %q thinking %q", r.Model, r.Thinking)
	}
	rec := toolRecords(h)
	if len(rec) != 1 || string(rec[0]["result"].(json.RawMessage)) != `{"answer":"Rain in Tokyo tomorrow.","sources":[{"title":"weather.example","url":"https://weather.example/tokyo"}]}` {
		t.Fatalf("chat.tool %+v", rec)
	}
	final := h.streams[len(h.streams)-1].final.PlainText()
	if !strings.HasPrefix(final, "It'll rain.") || !strings.Contains(final, "Sources: weather.example") {
		t.Errorf("reply %q", final)
	}
	if got, _ := lastReply(h)["sources"].([]llm.Source); len(got) != 1 || got[0] != weather {
		t.Errorf("chat.reply sources %+v", lastReply(h)["sources"])
	}
}

// read_page has a step read the page with url_context; an address that is
// not http or https is refused before any step is asked.
func TestReadPage(t *testing.T) {
	t.Parallel()
	h := newHarness(t, searchingProfile("luna"))
	h.llm["free"].responses = []llm.Response{answer("A recipe for éclairs.")}
	h.llm["luna"].responses = []llm.Response{
		calling(readPageTool, map[string]string{"url": "ftp://files.example/x", "question": "what is it?"}),
		calling(readPageTool, map[string]string{"url": "https://cake.example/eclair", "question": "what is it?"}),
		answer("Éclairs!"),
	}
	h.mustHandle(h.message("Alice", "luna what's at https://cake.example/eclair"))
	reqs := h.llm["free"].requests
	if len(reqs) != 1 {
		t.Fatalf("free: %d requests", len(reqs))
	}
	if got := builtinsOf(reqs[0]); len(got) != 1 || got[0] != llm.BuiltinURLContext || reqs[0].System != readSystem ||
		lastUserText(reqs[0]) != "Page: https://cake.example/eclair\n\nQuestion: what is it?" {
		t.Errorf("request %+v", reqs[0])
	}
	rec := toolRecords(h)
	if len(rec) != 2 || !strings.Contains(rec[0]["error"].(string), "want an http or https address") || rec[1]["error"] != nil {
		t.Fatalf("chat.tool %+v", rec)
	}
}

// When every step fails, the agent is told so and answers all the same.
func TestSearchFailsWhenEveryStepFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t, searchingProfile("luna"))
	h.llm["free"].errs = []error{errors.New("free: HTTP 503: busy")}
	h.llm["paid"].responses = []llm.Response{{Turn: llm.Turn{Role: llm.RoleModel, Content: otogi.Message{}}, Finish: llm.FinishBlocked, Reason: "SAFETY"}}
	h.llm["luna"].responses = []llm.Response{calling(searchTool, map[string]string{"query": "q"}), answer("No idea.")}
	h.mustHandle(h.message("Alice", "luna what's new?"))
	rec := toolRecords(h)
	if len(rec) != 1 {
		t.Fatalf("chat.tool %+v", rec)
	}
	msg, _ := rec[0]["error"].(string)
	for _, want := range []string{"could not look it up", "step 1 (free g): free: HTTP 503: busy", "step 2 (paid g2): blocked: SAFETY"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q, want %q in it", msg, want)
		}
	}
	if final := h.streams[len(h.streams)-1].final.PlainText(); final != "No idea." {
		t.Errorf("reply %q", final)
	}
}

// Without search, the provider gets the built-ins as before.
func TestBuiltinsWithoutSearch(t *testing.T) {
	t.Parallel()
	p := searchingProfile("luna")
	p.Search = nil
	h := newHarness(t, p)
	h.mustHandle(h.message("Alice", "luna hi"))
	req := h.llm["luna"].requests[0]
	if got := builtinsOf(req); len(got) != 3 || offers(req, searchTool) || offers(req, readPageTool) {
		t.Errorf("built-ins %v, tools %+v", got, req.Tools)
	}
}

// search needs a built-in to answer, and steps with providers; judge.brief
// is satisfied by the built-ins search answers.
func TestSearchSettings(t *testing.T) {
	t.Parallel()
	known := func(name string) (llm.Provider, error) {
		if name == "nowhere" {
			return nil, errors.New("not among the providers")
		}
		return &provider{}, nil
	}
	refusedAt := func(p ProfileConfig, path string) {
		t.Helper()
		_, err := New(Config{Profiles: []ProfileConfig{p}}, known, nil)
		var se *otogi.SettingError
		if !errors.As(err, &se) || se.Path != path {
			t.Errorf("err %v, want a refusal at %s", err, path)
		}
	}
	p := searchingProfile("luna")
	p.Tools = []string{llm.BuiltinCodeExecution}
	refusedAt(p, "profiles[0].search")
	p = searchingProfile("luna")
	p.Search.Steps[1].Provider = "nowhere"
	refusedAt(p, "profiles[0].search.steps[1].provider")
	p = searchingProfile("luna")
	p.Search.Steps = nil
	refusedAt(p, "profiles[0].search.steps")

	p = searchingProfile("luna")
	p.Tools = []string{llm.BuiltinWebSearch}
	p.Judge = &JudgeConfig{Brief: &BriefConfig{}}
	if _, err := New(Config{Profiles: []ProfileConfig{p}}, known, nil); err != nil {
		t.Fatalf("brief with search: %v", err)
	}
}

// A step that answers nothing is passed over like one that fails: the next
// step's answer is what the agent gets, and the call does not fail.
func TestSearchPassesOverAnEmptyAnswer(t *testing.T) {
	t.Parallel()
	h := newHarness(t, searchingProfile("luna"))
	h.llm["free"].responses = []llm.Response{answer("  \n")}
	h.llm["paid"].responses = []llm.Response{answer("Rain in Tokyo tomorrow.")}
	h.llm["luna"].responses = []llm.Response{calling(searchTool, map[string]string{"query": "Tokyo weather tomorrow"}), answer("It'll rain.")}
	h.mustHandle(h.message("Alice", "luna will it rain tomorrow?"))
	if len(h.llm["paid"].requests) != 1 {
		t.Fatalf("paid: %d requests, want the empty answer passed over", len(h.llm["paid"].requests))
	}
	rec := toolRecords(h)
	if len(rec) != 1 || rec[0]["error"] != nil || string(rec[0]["result"].(json.RawMessage)) != `{"answer":"Rain in Tokyo tomorrow."}` {
		t.Fatalf("chat.tool %+v", rec)
	}
}

// A page cited twice, by two searches of one reply and by the agent's own
// answer, ends the reply once.
func TestSearchCitesAPageOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t, searchingProfile("luna"))
	weather := llm.Source{Title: "weather.example", URL: "https://weather.example/tokyo"}
	rain := llm.Source{Title: "rain.example", URL: "https://rain.example/"}
	h.llm["free"].responses = []llm.Response{grounded("Rain tomorrow.", weather), grounded("Rain all week.", weather, rain)}
	h.llm["luna"].responses = []llm.Response{
		calling(searchTool, map[string]string{"query": "Tokyo weather tomorrow"}),
		calling(searchTool, map[string]string{"query": "Tokyo weather this week"}),
		grounded("It'll rain all week.", weather),
	}
	h.mustHandle(h.message("Alice", "luna will it rain this week?"))
	if got, _ := lastReply(h)["sources"].([]llm.Source); len(got) != 2 || got[0] != weather || got[1] != rain {
		t.Fatalf("chat.reply sources %+v, want each page once", lastReply(h)["sources"])
	}
	if final := h.streams[len(h.streams)-1].final.PlainText(); strings.Count(final, "weather.example") != 1 {
		t.Errorf("reply %q, want weather.example once", final)
	}
}
