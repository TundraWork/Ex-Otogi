// Package chat is the contract the chat module provides beyond its
// messages: MemoryAdminService, through which the management plane reads
// and changes what agents remember of each chat. A caller looks it up with
// otogi.Lookup[MemoryAdmin].
package chat

import (
	"context"
	"errors"
	"time"

	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// MemoryAdminService is the name the chat module provides MemoryAdmin under.
const MemoryAdminService = "chat.memory.admin"

// How a memory entry was first written. A batch's rewrite keeps its
// entry's source; a merge keeps the source of the entry merged into.
const (
	// FromBatch is an entry a batch of messages noted.
	FromBatch = "batch"
	// FromRemember is an entry the agent noted with remember, asked to.
	FromRemember = "remember"
	// FromPanel is the operator's: added in the control panel. It is never
	// forgotten, counts toward no limit, and no batch changes it.
	FromPanel = "panel"
)

// Errors MemoryAdmin fails with.
var (
	// ErrNoBook is an agent that has no book of a chat: it does not keep
	// a memory of it, and remembers nothing of it under any account.
	ErrNoBook = errors.New("chat: no such memory book")
	// ErrNoMemory is an entry not in the book named.
	ErrNoMemory = errors.New("chat: no such memory")
	// ErrInactiveBook is a change other than a removal to a book its agent
	// no longer keeps.
	ErrInactiveBook = errors.New("chat: memory book not in use")
	// ErrInvalidMemory is an entry that can't be written as given.
	ErrInvalidMemory = errors.New("chat: invalid memory")
)

// MemoryPerson is someone an entry is about: their actor ID, their name when
// it was noted, and what they are called now, as the agent is told it,
// Noted unless they have been renamed since; both without the marks of
// their standing.
type MemoryPerson struct {
	Actor, Noted, Name string
}

// Memory is one entry of an agent's book of a chat.
type Memory struct {
	ID     int64
	Text   string
	People []MemoryPerson
	// Class is what kind of thing it is; empty for the operator's.
	Class string
	// Source is FromBatch, FromRemember, or FromPanel. AddedBy is, for
	// FromPanel, who added it, as the management plane names its caller;
	// for FromRemember, who asked, as platform:actor, joined by ", " when
	// several did (empty for entries noted before it was kept). A rewrite
	// keeps both; a merge keeps those of the entry merged into.
	Source, AddedBy string
	Noted, Updated  time.Time
	// Clarity is how clearly it is remembered now, 1 when just reviewed;
	// it is forgotten at Forgets, when its clarity falls past the floor.
	// The operator's entries have neither.
	Clarity float64
	Forgets time.Time
}

// MemoryBook is what an agent remembers of a chat.
type MemoryBook struct {
	// Agent is the profile's name; Title, what it is called; Account, the
	// bot's account the book is of.
	Agent, Title, Account string
	// Active is whether the agent keeps this book now: it keeps a memory of
	// the chat, and the book is of the chat's account. A book not in use
	// is not read; it is forgotten only while the agent keeps a memory at
	// all. Its entries may only be removed.
	Active bool
	// Entries are oldest first.
	Entries []Memory
}

// NewMemory is an entry the operator adds, or what an edit sets. People
// map actor IDs to names.
type NewMemory struct {
	Text   string
	People map[string]string
}

// MemoryAdmin reads and changes agents' memories of chats, recording each
// change as chat.memory, by the given caller and on no event. It is safe
// for concurrent use.
type MemoryAdmin interface {
	// Books returns every book of chat's platform and conversation, of any
	// account: those kept now, empty or not, and those that hold entries
	// though not in use. chat's account is the one in use.
	Books(ctx context.Context, chat otogi.Destination) ([]MemoryBook, error)
	// Add adds the operator's entry to agent's book of chat. It fails with
	// ErrNoBook when the agent has no book of chat, ErrInactiveBook when
	// it does not keep one of chat's account now, and ErrInvalidMemory for
	// text that is empty or too long once collapsed, or a person with no
	// ID. A person with no name is named by their ID.
	Add(ctx context.Context, chat otogi.Destination, agent string, m NewMemory, by string) (Memory, error)
	// Edit sets entry id's text and, when people is not nil, who it is
	// about; only the operator's entries take people. Nothing else of the
	// entry changes, so when it fades does not. It fails as Add does,
	// with ErrNoMemory, and with ErrInvalidMemory for people on an entry
	// not the operator's.
	Edit(ctx context.Context, chat otogi.Destination, agent string, id int64, text string, people map[string]string, by string) (Memory, error)
	// Remove removes entry id of agent's books of chat's platform and
	// conversation, in use or not, of any account. It fails with ErrNoBook
	// or ErrNoMemory.
	Remove(ctx context.Context, chat otogi.Destination, agent string, id int64, by string) error
}
