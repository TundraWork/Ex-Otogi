package chat

// The control panel reads and changes what agents remember through
// memoryAdmin, the module's contract.MemoryAdmin. The operator may add
// entries of their own, which never fade and which batches only read, and
// edit or remove any. An edit of the agent's own entry sets its text alone:
// when it fades does not change, and a batch may rewrite it later. Books
// are by agent and account; the panel names a chat by platform and
// conversation, so every account's books of it are shown, those of an
// account other than the chat's now as not in use. Each change is recorded
// as chat.memory.

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	contract "github.com/TundraWork/Ex-Otogi/pkg/chat"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// memoryAdminMostRunes is the most an operator's entry may say, as an
// entry the agent notes with remember.
const memoryAdminMostRunes = rememberMostRunes

type memoryAdmin struct{ m *Module }

// keepsMemoryOf reports whether p keeps a memory of chat now: it has a
// memory block, and chat is on its allowlist, as the batches go.
func (m *Module) keepsMemoryOf(p *profile, chat otogi.Destination) bool {
	return p != nil && p.memory != nil && m.host.Allowed(p.Name, string(chat.Platform)+":"+string(chat.Conversation))
}

// active reports whether agent's book b is in use: the agent keeps a
// memory of the chat, and b is of its account now, chat's.
func (m *Module) active(b memoryBook, chat otogi.Destination) bool {
	return b.to.Account == chat.Account && m.keepsMemoryOf(m.byName[b.profile], chat)
}

func (a memoryAdmin) Books(ctx context.Context, chat otogi.Destination) ([]contract.MemoryBook, error) {
	m := a.m
	held, err := m.store.memoryBooks(ctx, chat.Platform, chat.Conversation)
	if err != nil {
		return nil, err
	}
	// Those in use first, in the profiles' order, empty or not; then the
	// rest.
	var books []memoryBook
	for _, p := range m.profiles {
		if m.keepsMemoryOf(p, chat) {
			books = append(books, memoryBook{profile: p.Name, to: chat})
		}
	}
	for _, b := range held {
		if !slices.Contains(books, b) {
			books = append(books, b)
		}
	}
	now := m.now()
	out := make([]contract.MemoryBook, 0, len(books))
	for _, b := range books {
		entries, err := m.store.book(ctx, b.profile, b.to)
		if err != nil {
			return nil, err
		}
		shown, err := m.memoriesOf(ctx, b.to, entries, now)
		if err != nil {
			return nil, err
		}
		title := b.profile
		if p := m.byName[b.profile]; p != nil {
			title = p.title()
		}
		out = append(out, contract.MemoryBook{Agent: b.profile, Title: title, Account: string(b.to.Account), Active: m.active(b, chat), Entries: shown})
	}
	return out, nil
}

// hasBook reports whether agent has a book of chat's platform and
// conversation, in use or not.
func (a memoryAdmin) hasBook(ctx context.Context, chat otogi.Destination, agent string) (bool, error) {
	if a.m.keepsMemoryOf(a.m.byName[agent], chat) {
		return true, nil
	}
	held, err := a.m.store.memoryBooks(ctx, chat.Platform, chat.Conversation)
	return slices.ContainsFunc(held, func(b memoryBook) bool { return b.profile == agent }), err
}

func (a memoryAdmin) Add(ctx context.Context, chat otogi.Destination, agent string, nm contract.NewMemory, by string) (contract.Memory, error) {
	m := a.m
	started := m.now()
	if ok, err := a.hasBook(ctx, chat, agent); err != nil {
		return contract.Memory{}, err
	} else if !ok {
		return contract.Memory{}, contract.ErrNoBook
	}
	if !m.active(memoryBook{profile: agent, to: chat}, chat) {
		return contract.Memory{}, contract.ErrInactiveBook
	}
	text, err := adminText(nm.Text)
	if err != nil {
		return contract.Memory{}, err
	}
	people, err := adminPeople(nm.People)
	if err != nil {
		return contract.Memory{}, err
	}
	if people == nil {
		people = map[string]string{}
	}
	e := memoryEntry{Text: text, People: people, Reviewed: started, Created: started, Updated: started, Source: contract.FromPanel, AddedBy: by}
	if e.ID, err = m.store.addMemory(ctx, agent, chat, e); err != nil {
		return contract.Memory{}, err
	}
	m.recordMemory(ctx, chat, "ok", started, map[string]any{"profile": agent, "action": "add", "by": by, "entry": adminRecord(e)})
	return a.one(ctx, chat, e, started)
}

func (a memoryAdmin) Edit(ctx context.Context, chat otogi.Destination, agent string, id int64, text string, people map[string]string, by string) (contract.Memory, error) {
	m := a.m
	started := m.now()
	b, e, err := a.entry(ctx, chat, agent, id)
	if err != nil {
		return contract.Memory{}, err
	}
	if !m.active(b, chat) {
		return contract.Memory{}, contract.ErrInactiveBook
	}
	if people != nil && !e.kept() {
		return contract.Memory{}, fmt.Errorf("%w: only the operator's entries say who they are about here", contract.ErrInvalidMemory)
	}
	if text, err = adminText(text); err != nil {
		return contract.Memory{}, err
	}
	if people, err = adminPeople(people); err != nil {
		return contract.Memory{}, err
	}
	ok, err := m.store.editMemory(ctx, id, text, people, started)
	if err != nil {
		return contract.Memory{}, err
	}
	if !ok {
		return contract.Memory{}, contract.ErrNoMemory
	}
	before := adminRecord(e)
	e.Text, e.Updated = text, started
	if people != nil {
		e.People = people
	}
	m.recordMemory(ctx, chat, "ok", started, map[string]any{"profile": agent, "action": "edit", "by": by, "before": before, "entry": adminRecord(e)})
	// What the store holds now: a review may have come between.
	_, e, ok, err = m.store.memoryByID(ctx, id)
	if err != nil {
		return contract.Memory{}, err
	}
	if !ok {
		return contract.Memory{}, contract.ErrNoMemory
	}
	return a.one(ctx, chat, e, started)
}

func (a memoryAdmin) Remove(ctx context.Context, chat otogi.Destination, agent string, id int64, by string) error {
	m := a.m
	started := m.now()
	b, e, err := a.entry(ctx, chat, agent, id)
	if err != nil {
		return err
	}
	ok, err := m.store.removeMemory(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return contract.ErrNoMemory
	}
	m.recordMemory(ctx, b.to, "ok", started, map[string]any{"profile": agent, "action": "delete", "by": by, "entry": adminRecord(e)})
	return nil
}

// entry returns entry id and its book, which must be agent's, of chat's
// platform and conversation, of any account.
func (a memoryAdmin) entry(ctx context.Context, chat otogi.Destination, agent string, id int64) (memoryBook, memoryEntry, error) {
	if ok, err := a.hasBook(ctx, chat, agent); err != nil {
		return memoryBook{}, memoryEntry{}, err
	} else if !ok {
		return memoryBook{}, memoryEntry{}, contract.ErrNoBook
	}
	b, e, ok, err := a.m.store.memoryByID(ctx, id)
	if err != nil {
		return memoryBook{}, memoryEntry{}, err
	}
	if !ok || b.profile != agent || b.to.Platform != chat.Platform || b.to.Conversation != chat.Conversation {
		return memoryBook{}, memoryEntry{}, contract.ErrNoMemory
	}
	return b, e, nil
}

// one is e as the panel shows it.
func (a memoryAdmin) one(ctx context.Context, chat otogi.Destination, e memoryEntry, now time.Time) (contract.Memory, error) {
	out, err := a.m.memoriesOf(ctx, chat, []memoryEntry{e}, now)
	if err != nil {
		return contract.Memory{}, err
	}
	return out[0], nil
}

// adminText is an operator's entry's text: with no mark, on one line, as
// the book shows entries, at most memoryAdminMostRunes.
func adminText(s string) (string, error) {
	s = strings.Join(strings.Fields(withoutOperatorMark(s)), " ")
	switch {
	case s == "":
		return "", fmt.Errorf("%w: the text is empty", contract.ErrInvalidMemory)
	case utf8.RuneCountInString(s) > memoryAdminMostRunes:
		return "", fmt.Errorf("%w: the text is longer than %d characters", contract.ErrInvalidMemory, memoryAdminMostRunes)
	}
	return s, nil
}

// adminPeople are who an operator's entry is about: each by an actor ID,
// named without marks, by the ID when the directory knows no name.
func adminPeople(people map[string]string) (map[string]string, error) {
	if people == nil {
		return nil, nil
	}
	out := make(map[string]string, len(people))
	for id, name := range people {
		if id == "" || strings.IndexFunc(id, unicode.IsSpace) >= 0 {
			return nil, fmt.Errorf("%w: a person's ID %q", contract.ErrInvalidMemory, id)
		}
		out[id] = cmp.Or(strings.Join(strings.Fields(withoutOperatorMark(name)), " "), id)
	}
	return out, nil
}

// adminRecord is an entry as a chat.memory record of the panel's change
// shows it.
func adminRecord(e memoryEntry) map[string]any {
	return map[string]any{"id": e.ID, "text": e.Text, "people": slices.Sorted(maps.Values(e.People)), "source": cmp.Or(e.Source, contract.FromBatch)}
}

// memoriesOf are entries of chat as the panel shows them at now: people by
// their name noted and the one they go by now, as namesNow tells the agent.
func (m *Module) memoriesOf(ctx context.Context, chat otogi.Destination, entries []memoryEntry, now time.Time) ([]contract.Memory, error) {
	current, renamed, err := m.peopleNow(ctx, chat, entries)
	if err != nil {
		return nil, err
	}
	out := make([]contract.Memory, 0, len(entries))
	for _, e := range entries {
		c := contract.Memory{ID: e.ID, Text: e.Text, Class: e.Class, Source: cmp.Or(e.Source, contract.FromBatch), AddedBy: e.AddedBy, Noted: e.Created, Updated: e.Updated}
		for _, id := range slices.Sorted(maps.Keys(e.People)) {
			noted := bareName(e.People[id])
			name := noted
			if renamed[[2]string{id, e.People[id]}] {
				name = bareName(current[id])
			}
			c.People = append(c.People, contract.MemoryPerson{Actor: id, Noted: noted, Name: name})
		}
		if !e.kept() {
			c.Clarity = math.Round(clarity(e, now)*100) / 100
			c.Forgets = now.Add(time.Duration(daysLeft(e, now) * 24 * float64(time.Hour)))
		}
		out = append(out, c)
	}
	return out, nil
}
