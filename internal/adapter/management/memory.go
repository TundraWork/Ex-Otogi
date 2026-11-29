package management

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/TundraWork/Ex-Otogi/pkg/chat"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// MemoryPerson is someone a memory is about.
type MemoryPerson struct {
	Actor string `json:"actor"`
	Noted string `json:"noted" doc:"Their name when it was noted, without the marks of their standing."`
	Name  string `json:"name" doc:"What they are called now, as the agent is told: noted unless they have been renamed since."`
}

// Memory is one entry of an agent's memory of a chat.
type Memory struct {
	ID      int64          `json:"id"`
	Text    string         `json:"text"`
	People  []MemoryPerson `json:"people" nullable:"false" doc:"Who it is about; empty when it is about the chat itself."`
	Class   string         `json:"class,omitempty" doc:"What kind of thing it is; empty for the operator's."`
	Source  string         `json:"source" enum:"batch,remember,panel" doc:"How it was first written: by a batch of messages, by the agent asked to remember, or by the operator here."`
	AddedBy string         `json:"added_by,omitempty" doc:"For the operator's, who added it; for one the agent was asked to remember, who asked, as platform:actor, joined by \", \" when several did (absent for those noted before this was kept)."`
	Noted   time.Time      `json:"noted_at"`
	Updated time.Time      `json:"updated_at"`
	Clarity *float64       `json:"clarity,omitempty" doc:"How clearly it is remembered, 1 when just reviewed; it is forgotten under 0.2. The operator's never fade and have none."`
	Forgets *time.Time     `json:"forgets_at,omitempty" doc:"When it will be forgotten unless reviewed first. The operator's have none."`
}

func memoryOf(m chat.Memory) Memory {
	out := Memory{ID: m.ID, Text: m.Text, People: []MemoryPerson{}, Class: m.Class, Source: m.Source, AddedBy: m.AddedBy, Noted: m.Noted, Updated: m.Updated}
	for _, p := range m.People {
		out.People = append(out.People, MemoryPerson{Actor: p.Actor, Noted: p.Noted, Name: p.Name})
	}
	if m.Source != chat.FromPanel {
		clarity, forgets := m.Clarity, m.Forgets
		out.Clarity, out.Forgets = &clarity, &forgets
	}
	return out
}

// MemoryBook is what an agent remembers of a chat.
type MemoryBook struct {
	Agent   string   `json:"agent" doc:"The chat module's profile."`
	Title   string   `json:"title" doc:"What the agent is called."`
	Account string   `json:"account" doc:"The bot's account the book is of."`
	Active  bool     `json:"active" doc:"Whether the agent keeps this book now: it keeps a memory of the chat, and the book is of the account the chat is seen with now. A book not in use is not read, and its entries may only be deleted; it is forgotten only while the agent keeps a memory at all."`
	Entries []Memory `json:"entries" nullable:"false" doc:"Oldest first."`
}

// MemoryList is every agent's memory of a chat.
type MemoryList struct {
	Books []MemoryBook `json:"books" nullable:"false"`
}

// MemoryBookPath names an agent's memory of a chat in a route.
type MemoryBookPath struct {
	ChatPath
	Agent string `path:"agent" doc:"The chat module's profile."`
}

// MemoryPath names one memory in a route.
type MemoryPath struct {
	MemoryBookPath
	ID int64 `path:"id" minimum:"1"`
}

// MemoryBody is an operator's memory: its text, and who it is about, by
// actor ID to their name.
type MemoryBody struct {
	Text   string            `json:"text" minLength:"1" maxLength:"1200" doc:"At most 300 characters once spaces are collapsed."`
	People map[string]string `json:"people,omitempty" doc:"Who it is about: actor ID to name, as the chat's people_seen gives them. Left out, it is about the chat itself."`
}

// MemoryEditBody is what an edit sets.
type MemoryEditBody struct {
	Text   string            `json:"text" minLength:"1" maxLength:"1200" doc:"At most 300 characters once spaces are collapsed."`
	People map[string]string `json:"people,omitempty" doc:"Who it is about; only the operator's memories take it. Left out, it stays as it is."`
}

// registerMemory serves the chat module's memories of each chat. memory
// returns the running chat module's service, or false when it is not
// running.
func registerMemory(api huma.API, events *EventLog, memory func() (chat.MemoryAdmin, bool)) {
	tags := []string{"Memory"}
	// open finds the chat, as the directory has seen it, and the service.
	open := func(ctx context.Context, key string) (chat.MemoryAdmin, otogi.Destination, error) {
		if _, _, err := chatKey(key); err != nil {
			return nil, otogi.Destination{}, err
		}
		admin, ok := memory()
		if !ok {
			return nil, otogi.Destination{}, huma.Error503ServiceUnavailable("the chat module is not running")
		}
		chats, err := events.Chats(ctx)
		if err != nil {
			return nil, otogi.Destination{}, problem(err)
		}
		i := slices.IndexFunc(chats, func(c Chat) bool { return c.Key() == key })
		if i < 0 {
			return nil, otogi.Destination{}, huma.Error404NotFound("the bot has not seen chat " + key)
		}
		c := chats[i]
		return admin, otogi.Destination{Platform: otogi.PlatformID(c.Platform), Account: otogi.AccountID(c.Account), Conversation: otogi.ConversationID(c.Conversation)}, nil
	}
	// found maps the service's errors: a book or memory that is not there
	// is 404, a change to a book not in use 409, an invalid memory 422.
	found := func(err error) error {
		switch {
		case errors.Is(err, chat.ErrNoBook), errors.Is(err, chat.ErrNoMemory):
			return huma.Error404NotFound(err.Error())
		case errors.Is(err, chat.ErrInactiveBook):
			return huma.Error409Conflict(err.Error())
		case errors.Is(err, chat.ErrInvalidMemory):
			return huma.Error422UnprocessableEntity(err.Error())
		}
		return problem(err)
	}
	huma.Register(api, huma.Operation{OperationID: "list-chat-memory", Method: http.MethodGet, Path: "/api/modules/chat/memory/{chat}", Summary: "What agents remember of a chat",
		Description: "One book per agent and account: those in use, empty or not, and those that hold entries though not in use (active false): their agent no longer keeps a memory of the chat, or they are of an account other than the one the chat is seen with now. 404 when the bot has not seen the chat; 503 while the chat module is not running.", Tags: tags},
		func(ctx context.Context, in *ChatPath) (*struct{ Body MemoryList }, error) {
			admin, to, err := open(ctx, in.Chat)
			if err != nil {
				return nil, err
			}
			books, err := admin.Books(ctx, to)
			if err != nil {
				return nil, found(err)
			}
			out := MemoryList{Books: make([]MemoryBook, len(books))}
			for i, b := range books {
				out.Books[i] = MemoryBook{Agent: b.Agent, Title: b.Title, Account: b.Account, Active: b.Active, Entries: make([]Memory, len(b.Entries))}
				for j, m := range b.Entries {
					out.Books[i].Entries[j] = memoryOf(m)
				}
			}
			return &struct{ Body MemoryList }{out}, nil
		})
	huma.Register(api, huma.Operation{OperationID: "add-chat-memory", Method: http.MethodPost, Path: "/api/modules/chat/memory/{chat}/{agent}", Summary: "Add the operator's memory",
		Description: "It is never forgotten, and no batch of messages changes it. 404 when the agent has no book of the chat, 409 when its book is not in use. Recorded as chat.memory by the caller.", Tags: tags,
		DefaultStatus: http.StatusCreated},
		func(ctx context.Context, in *struct {
			MemoryBookPath
			Body MemoryBody
		},
		) (*struct{ Body Memory }, error) {
			admin, to, err := open(ctx, in.Chat)
			if err != nil {
				return nil, err
			}
			m, err := admin.Add(ctx, to, in.Agent, chat.NewMemory{Text: in.Body.Text, People: in.Body.People}, caller(ctx))
			if err != nil {
				return nil, found(err)
			}
			return &struct{ Body Memory }{memoryOf(m)}, nil
		})
	huma.Register(api, huma.Operation{OperationID: "edit-chat-memory", Method: http.MethodPatch, Path: "/api/modules/chat/memory/{chat}/{agent}/{id}", Summary: "Edit a memory",
		Description: "Sets its text and, for the operator's, who it is about; nothing else, so when it fades does not change, and a batch may rewrite one that is not the operator's later. 422 for people on one that is not the operator's. Recorded as chat.memory by the caller.", Tags: tags},
		func(ctx context.Context, in *struct {
			MemoryPath
			Body MemoryEditBody
		},
		) (*struct{ Body Memory }, error) {
			admin, to, err := open(ctx, in.Chat)
			if err != nil {
				return nil, err
			}
			m, err := admin.Edit(ctx, to, in.Agent, in.ID, in.Body.Text, in.Body.People, caller(ctx))
			if err != nil {
				return nil, found(err)
			}
			return &struct{ Body Memory }{memoryOf(m)}, nil
		})
	huma.Register(api, huma.Operation{OperationID: "delete-chat-memory", Method: http.MethodDelete, Path: "/api/modules/chat/memory/{chat}/{agent}/{id}", Summary: "Delete a memory",
		Description: "From any of the agent's books of the chat, in use or not, of any account. Recorded as chat.memory by the caller.", Tags: tags,
		DefaultStatus: http.StatusNoContent},
		func(ctx context.Context, in *MemoryPath) (*struct{}, error) {
			admin, to, err := open(ctx, in.Chat)
			if err != nil {
				return nil, err
			}
			if err := admin.Remove(ctx, to, in.Agent, in.ID, caller(ctx)); err != nil {
				if errors.Is(err, chat.ErrNoMemory) {
					return nil, huma.Error404NotFound("there is no memory " + strconv.FormatInt(in.ID, 10) + " in " + in.Agent + "'s book of " + in.Chat)
				}
				return nil, found(err)
			}
			return nil, nil
		})
}
