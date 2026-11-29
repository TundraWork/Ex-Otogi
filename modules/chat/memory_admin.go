package chat

// The control panel reads and changes what agents remember through
// memoryAdmin, the module's contract.MemoryAdmin. The operator may add
// entries of their own, which never fade and which batches only read, and
// edit or remove any. An edit of the agent's own entry sets its text alone:
// when it fades does not change, and a batch may rewrite it later. Each
// change is recorded as chat.memory.

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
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

func (a memoryAdmin) Books(ctx context.Context, chat otogi.Destination) ([]contract.MemoryBook, error) {
	m := a.m
	held, err := m.store.memoryAgents(ctx, chat)
	if err != nil {
		return nil, err
	}
	// Those kept now first, in the profiles' order, then those not.
	var agents []string
	for _, p := range m.profiles {
		if m.keepsMemoryOf(p, chat) {
			agents = append(agents, p.Name)
		}
	}
	for _, name := range held {
		if !slices.Contains(agents, name) {
			agents = append(agents, name)
		}
	}
	now := m.now()
	out := make([]contract.MemoryBook, 0, len(agents))
	for _, name := range agents {
		book, err := m.store.book(ctx, name, chat)
		if err != nil {
			return nil, err
		}
		p := m.byName[name]
		title := name
		if p != nil {
			title = p.title()
		}
		out = append(out, contract.MemoryBook{Agent: name, Title: title, Active: m.keepsMemoryOf(p, chat), Entries: memoriesOf(book, now)})
	}
	return out, nil
}

// bookOf checks that agent has a book of chat: that it keeps one now, or
// remembers something of it still.
func (a memoryAdmin) bookOf(ctx context.Context, chat otogi.Destination, agent string) (active bool, err error) {
	if a.m.keepsMemoryOf(a.m.byName[agent], chat) {
		return true, nil
	}
	held, err := a.m.store.memoryAgents(ctx, chat)
	if err != nil {
		return false, err
	}
	if !slices.Contains(held, agent) {
		return false, contract.ErrNoBook
	}
	return false, nil
}

func (a memoryAdmin) Add(ctx context.Context, chat otogi.Destination, agent string, nm contract.NewMemory, by string) (contract.Memory, error) {
	m := a.m
	started := m.now()
	active, err := a.bookOf(ctx, chat, agent)
	if err != nil {
		return contract.Memory{}, err
	}
	if !active {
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
	return memoriesOf([]memoryEntry{e}, started)[0], nil
}

func (a memoryAdmin) Edit(ctx context.Context, chat otogi.Destination, agent string, id int64, text string, people map[string]string, by string) (contract.Memory, error) {
	m := a.m
	started := m.now()
	e, active, err := a.entry(ctx, chat, agent, id)
	if err != nil {
		return contract.Memory{}, err
	}
	if !active {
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
	if e, ok, err = m.store.memoryOf(ctx, agent, chat, id); err != nil {
		return contract.Memory{}, err
	} else if !ok {
		return contract.Memory{}, contract.ErrNoMemory
	}
	return memoriesOf([]memoryEntry{e}, started)[0], nil
}

func (a memoryAdmin) Remove(ctx context.Context, chat otogi.Destination, agent string, id int64, by string) error {
	m := a.m
	started := m.now()
	e, _, err := a.entry(ctx, chat, agent, id)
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
	m.recordMemory(ctx, chat, "ok", started, map[string]any{"profile": agent, "action": "delete", "by": by, "entry": adminRecord(e)})
	return nil
}

// entry returns entry id of agent's book of chat, and whether the book is
// in use.
func (a memoryAdmin) entry(ctx context.Context, chat otogi.Destination, agent string, id int64) (memoryEntry, bool, error) {
	active, err := a.bookOf(ctx, chat, agent)
	if err != nil {
		return memoryEntry{}, false, err
	}
	e, ok, err := a.m.store.memoryOf(ctx, agent, chat, id)
	if err != nil {
		return memoryEntry{}, false, err
	}
	if !ok {
		return memoryEntry{}, false, contract.ErrNoMemory
	}
	return e, active, nil
}

// adminText is an operator's entry's text: on one line, as the book shows
// entries, with no mark, at most memoryAdminMostRunes.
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

// adminPeople are who an operator's entry is about: each with an ID and a
// name, without marks.
func adminPeople(people map[string]string) (map[string]string, error) {
	if people == nil {
		return nil, nil
	}
	out := make(map[string]string, len(people))
	for id, name := range people {
		id, name = strings.TrimSpace(id), strings.Join(strings.Fields(withoutOperatorMark(name)), " ")
		if id == "" || name == "" {
			return nil, fmt.Errorf("%w: each person needs an ID and a name", contract.ErrInvalidMemory)
		}
		out[id] = name
	}
	return out, nil
}

// adminRecord is an entry as a chat.memory record of the panel's change
// shows it.
func adminRecord(e memoryEntry) map[string]any {
	return map[string]any{"id": e.ID, "text": e.Text, "people": slices.Sorted(maps.Values(e.People)), "source": cmp.Or(e.Source, contract.FromBatch)}
}

// bareName is a name without the marks of the bearer's standing.
var bareName = strings.NewReplacer(" "+operatorMark, "", " "+ownerMark, "", " "+adminMark, "").Replace

// memoriesOf are entries as the panel shows them at now.
func memoriesOf(entries []memoryEntry, now time.Time) []contract.Memory {
	out := make([]contract.Memory, 0, len(entries))
	for _, e := range entries {
		c := contract.Memory{ID: e.ID, Text: e.Text, Class: e.Class, Source: cmp.Or(e.Source, contract.FromBatch), AddedBy: e.AddedBy, Noted: e.Created, Updated: e.Updated}
		for _, id := range slices.Sorted(maps.Keys(e.People)) {
			c.People = append(c.People, contract.MemoryPerson{Actor: id, Noted: bareName(e.People[id])})
		}
		if !e.kept() {
			c.Clarity = math.Round(clarity(e, now)*100) / 100
			left := e.HalfLife * math.Log2(1/memoryForgetBelow)
			c.Forgets = e.Reviewed.Add(time.Duration(left * 24 * float64(time.Hour)))
		}
		out = append(out, c)
	}
	return out
}
