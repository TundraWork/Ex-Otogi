package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// The functions an agent with search calls in place of the built-in
// web_search and url_context: a model of its search steps, which has them
// built in, answers. They do not end the reply: the answer comes back for
// the agent to write its reply with.
const (
	searchTool   = "web_search"
	readPageTool = "read_page"
)

// What the search steps' models are told, searching and reading a page.
const (
	searchSystem = "You look things up on the web for another assistant. Search, then answer its question from what you found: the facts it asks for, with names, numbers, dates, and versions as the pages give them. Say what you could not find, and where pages disagree. Answer in the question's language, in a few short paragraphs at most."
	readSystem   = "You read a web page for another assistant. Read the page at the address it gives, then answer its question from the page. Say when the page could not be read or does not say. Answer in the question's language, in a few short paragraphs at most."
)

// searchOf is a validated search block.
type searchOf struct {
	steps   []searchStep
	timeout time.Duration // the longest one search or reading may take
	web     bool          // whether the agent has web_search
	read    bool          // whether the agent has read_page, for url_context
}

// searchStep is a SearchStep with its provider resolved.
type searchStep struct {
	SearchStep
	provider llm.Provider
}

// searcher is search in one reply: it keeps the pages what it found cites,
// for the reply to end with.
type searcher struct {
	s       *searchOf
	mu      sync.Mutex
	sources []llm.Source
}

// found is what a search or a reading returns to the agent.
type found struct {
	Answer  string       `json:"answer"`
	Sources []llm.Source `json:"sources,omitempty"`
}

// tools are the agent's functions: web_search for web_search in its tools,
// read_page for url_context.
func (r *searcher) tools() map[string]llm.Tool {
	out := map[string]llm.Tool{}
	if r.s.web {
		out[searchTool] = llm.NewTool(llm.Function{
			Name: searchTool,
			Description: `Search the web, for what changes or you are not sure of: news, prices, versions, weather, the details of games and software. ` +
				`Ask the whole question, with the names, places, and dates it needs: the search sees nothing of the chat. You get back an answer from the pages found, and their addresses.`,
			Parameters: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"the question, in full"}},"required":["query"]}`),
		}, func(ctx context.Context, _ otogi.Event, args json.RawMessage) (any, error) {
			var in struct {
				Query string `json:"query"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf(`want {"query": ...}: %w`, err)
			}
			if strings.TrimSpace(in.Query) == "" {
				return nil, errors.New("the query is empty")
			}
			return r.ask(ctx, llm.BuiltinWebSearch, searchSystem, in.Query)
		})
	}
	if r.s.read {
		out[readPageTool] = llm.NewTool(llm.Function{
			Name:        readPageTool,
			Description: `Read a web page by its address, such as a link in the chat, and get back the answer to a question about it.`,
			Parameters: json.RawMessage(`{"type":"object","properties":{` +
				`"url":{"type":"string","description":"the page's address, http or https"},` +
				`"question":{"type":"string","description":"what to find out from the page, in full"}},"required":["url","question"]}`),
		}, func(ctx context.Context, _ otogi.Event, args json.RawMessage) (any, error) {
			var in struct {
				URL      string `json:"url"`
				Question string `json:"question"`
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return nil, fmt.Errorf(`want {"url": ..., "question": ...}: %w`, err)
			}
			if u, err := url.Parse(in.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return nil, fmt.Errorf("%q: want an http or https address", in.URL)
			}
			if strings.TrimSpace(in.Question) == "" {
				return nil, errors.New("the question is empty")
			}
			return r.ask(ctx, llm.BuiltinURLContext, readSystem, "Page: "+in.URL+"\n\nQuestion: "+in.Question)
		})
	}
	return out
}

// ask has the first step that can answer content with the built-in tool
// builtin, keeping the pages its answer cites.
func (r *searcher) ask(ctx context.Context, builtin, system, content string) (found, error) {
	ctx, cancel := context.WithTimeout(ctx, r.s.timeout)
	defer cancel()
	var errs []error
	for i, st := range r.s.steps {
		req := llm.Request{
			Model: st.Model, System: system, Thinking: st.Thinking, Tools: []llm.ToolSpec{{Builtin: builtin}},
			Turns: []llm.Turn{{Role: llm.RoleUser, Content: otogi.TextMessage(content)}},
		}
		resp, err := st.provider.Generate(ctx, req, nil)
		failed := func(why string) {
			errs = append(errs, fmt.Errorf("step %d (%s %s): %s", i+1, st.Provider, st.Model, why))
		}
		switch {
		case err != nil:
			failed(err.Error())
		case resp.Finish == llm.FinishBlocked:
			failed("blocked: " + resp.Reason)
		case strings.TrimSpace(resp.Markdown) == "":
			failed("answered nothing")
		default:
			r.mu.Lock()
			r.sources = append(r.sources, resp.Sources...)
			r.mu.Unlock()
			return found{Answer: resp.Markdown, Sources: resp.Sources}, nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return found{}, fmt.Errorf("could not look it up: %w", errors.Join(errs...))
}

// cited is sources followed by the pages the reply's searches cited that
// sources has not, each page once.
func (r *searcher) cited(sources []llm.Source) []llm.Source {
	r.mu.Lock()
	defer r.mu.Unlock()
	sources = slices.Clone(sources)
	for _, s := range r.sources {
		if !slices.ContainsFunc(sources, func(o llm.Source) bool { return o.URL == s.URL }) {
			sources = append(sources, s)
		}
	}
	return sources
}
