package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	contract "github.com/TundraWork/Ex-Otogi/pkg/chat"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// owned adds the operator's entry to otogi's memory of chat1, as the panel
// does, and returns it.
func (h *harness) owned(text string, people map[string]string) contract.Memory {
	h.t.Helper()
	m, err := memoryAdmin{h.m}.Add(context.Background(), chat1, "otogi", contract.NewMemory{Text: text, People: people}, "panel:mihari")
	if err != nil {
		h.t.Fatal(err)
	}
	return m
}

// The operator's entries never fade, and count toward no limit: only the
// agent's own are forgotten, or cut when there are too many.
func TestMemoryOperatorsEntriesStay(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0, "+ p1 | event | Alice packs boxes")
	h.owned("The chat calls the bot ds", nil)
	h.chatter("Alice", "a", 20)
	h.remember()
	h.now = h.now.Add(400 * 24 * time.Hour)
	h.remember()
	b := h.book(chat1)
	if len(b) != 1 || b[0].Text != "The chat calls the bot ds" || !b[0].kept() {
		t.Fatalf("book %+v", b)
	}
	var changes []memoryChange
	for i := range memoryMaxEntries {
		changes = append(changes, memoryChange{entry: memoryEntry{Text: fmt.Sprintf("thing %d", i), People: map[string]string{}, Class: "person", HalfLife: 90, Reviewed: h.now, Created: h.now, Updated: h.now}})
	}
	if err := h.m.store.keepMemory(context.Background(), "otogi", chat1, changes, nil); err != nil {
		t.Fatal(err)
	}
	h.owned("Alice is the chat's owner", nil)
	h.remember()
	if b := h.book(chat1); len(b) != memoryMaxEntries+2 {
		t.Fatalf("%d entries: the operator's counted toward the limit", len(b))
	}
}

// A batch reads the operator's entries, marked kept, and changes none of
// them: an operation naming one is refused and recorded, and the rest of
// the answer is taken. A merge keeps the source of the entry merged into.
func TestMemoryBatchOnlyReadsTheOperatorsEntries(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0,
		"+ p1 | person | Alice drinks tea\n+ p1 | person | Alice drinks tea daily",
		"~ 1 | The chat calls the bot otogi\n= 1 2 | merged\n- 1\n~ 2 | Alice drinks green tea\n= 3 2 | Alice drinks green tea daily")
	h.owned("The chat calls the bot ds", nil)
	h.chatter("Alice", "a", 20)
	h.remember()
	b := h.book(chat1)
	if len(b) != 3 {
		t.Fatalf("book %+v", b)
	}
	if _, err := h.m.store.db.ExecContext(context.Background(), "UPDATE memories SET source = ?, added_by = ? WHERE id = ?", contract.FromRemember, "telegram:user:Alice", b[2].ID); err != nil {
		t.Fatal(err)
	}
	h.chatter("Alice", "b", 20)
	h.remember()
	now := section(h.llm["mem"].requests[1], memoryNowHeader)
	if !strings.Contains(now, "1. [") || !strings.Contains(now, ", kept] The chat calls the bot ds") {
		t.Errorf("the operator's entry is not marked kept:\n%s", now)
	}
	if !strings.Contains(h.llm["mem"].requests[1].System, "Entries marked kept were written by the operator: change none of them.") {
		t.Error("the rules don't say to leave kept entries alone")
	}
	b = h.book(chat1)
	if len(b) != 2 || b[0].Text != "The chat calls the bot ds" || b[1].ID != 3 || b[1].Text != "Alice drinks green tea daily" {
		t.Fatalf("book %+v", b)
	}
	// Merged into the entry the agent was asked to remember, it is still
	// that, though the batch's was merged with it.
	if b[1].Source != contract.FromRemember || b[1].AddedBy != "telegram:user:Alice" {
		t.Errorf("merged into a remember entry, it became %q added by %q", b[1].Source, b[1].AddedBy)
	}
	recs := h.memoryRecords()
	refused := fmt.Sprint(payloadOf(recs[len(recs)-1])["refused"])
	for _, want := range []string{"~ 1 | The chat calls the bot otogi", "= 1 2 | merged", "- 1"} {
		if !strings.Contains(refused, want) {
			t.Errorf("refused %s leaves out %q", refused, want)
		}
	}
}

// A recall's review leaves the operator's entries as they are: they never
// fade.
func TestMemoryRecallLeavesTheOperatorsEntries(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0)
	m := h.owned("The chat calls the bot ds", nil)
	h.noted(chat1, "Alice drinks tea", map[string]string{"user:Alice": "Alice"}, h.now)
	later := h.now.Add(30 * 24 * time.Hour)
	if err := h.m.store.reviewMemory(context.Background(), []int64{m.ID, m.ID + 1}, later, memoryRecallBoost); err != nil {
		t.Fatal(err)
	}
	b := h.book(chat1)
	if b[0].HalfLife != 0 || !b[0].Reviewed.Equal(h.now) {
		t.Errorf("the operator's entry was reviewed: %+v", b[0])
	}
	if b[1].HalfLife <= 90 || !b[1].Reviewed.Equal(later) {
		t.Errorf("the agent's entry was not reviewed: %+v", b[1])
	}
}

// With more candidates than are asked about, the operator's come first,
// however long ago they were added.
func TestMemoryCandidatesTheOperatorsFirst(t *testing.T) {
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0)
	h.now = noteDay
	m := h.owned("The chat calls the bot ds", nil)
	for i := range memoryCandidatesMost {
		h.noted(chat1, fmt.Sprintf("joke %d", i), map[string]string{}, noteDay.Add(time.Duration(i+1)*time.Hour))
	}
	got, _, err := h.m.memoryCandidates(context.Background(), h.m.byName["otogi"], []otogi.Event{h.message("Alice", "hi")})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != memoryCandidatesMost || got[0].ID != m.ID {
		t.Fatalf("%d candidates, the first %+v", len(got), got[0])
	}
}

func TestMemoryAdmin(t *testing.T) {
	ctx := context.Background()
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0, "+ p1 | event | Alice packs boxes")
	a := memoryAdmin{h.m}
	books, err := a.Books(ctx, chat1)
	if err != nil || len(books) != 1 || books[0].Agent != "otogi" || !books[0].Active || len(books[0].Entries) != 0 {
		t.Fatalf("an agent that keeps a memory of the chat, none yet: %+v %v", books, err)
	}
	for _, c := range []struct {
		m   contract.NewMemory
		err error
	}{
		{contract.NewMemory{Text: "  "}, contract.ErrInvalidMemory},
		{contract.NewMemory{Text: strings.Repeat("あ", memoryAdminMostRunes+1)}, contract.ErrInvalidMemory},
		{contract.NewMemory{Text: "⟦⟧"}, contract.ErrInvalidMemory},
		{contract.NewMemory{Text: "fine", People: map[string]string{"": "Alice"}}, contract.ErrInvalidMemory},
		{contract.NewMemory{Text: "fine", People: map[string]string{"user: Alice": "Alice"}}, contract.ErrInvalidMemory},
	} {
		if _, err := a.Add(ctx, chat1, "otogi", c.m, "panel:mihari"); !errors.Is(err, c.err) {
			t.Errorf("%+v: %v", c.m, err)
		}
	}
	if _, err := a.Add(ctx, chat1, "nobody", contract.NewMemory{Text: "fine"}, "panel:mihari"); !errors.Is(err, contract.ErrNoBook) {
		t.Errorf("an agent with no book: %v", err)
	}
	m, err := a.Add(ctx, chat1, "otogi", contract.NewMemory{Text: " Alice  ⟦operator⟧ owns\nthe chat ", People: map[string]string{"user:Alice": "Alice ⟦operator⟧"}}, "panel:mihari")
	if err != nil {
		t.Fatal(err)
	}
	if m.Text != "Alice owns the chat" || m.Source != contract.FromPanel || m.AddedBy != "panel:mihari" || len(m.People) != 1 || m.People[0].Noted != "Alice" || m.People[0].Name != "Alice" || !m.Forgets.IsZero() {
		t.Fatalf("added %+v", m)
	}
	// Someone the directory knows no name for is named by their ID.
	nameless, err := a.Add(ctx, chat1, "otogi", contract.NewMemory{Text: "Z is new", People: map[string]string{"user:Z": " "}}, "panel:mihari")
	if err != nil || nameless.People[0].Noted != "user:Z" {
		t.Fatalf("someone with no name: %+v %v", nameless, err)
	}
	if err := a.Remove(ctx, chat1, "otogi", nameless.ID, "panel:mihari"); err != nil {
		t.Fatal(err)
	}
	h.chatter("Alice", "a", 20)
	h.remember()
	hers := h.book(chat1)[1]

	// The agent's own: its text alone, and when it fades does not change.
	h.now = h.now.Add(24 * time.Hour)
	if _, err := a.Edit(ctx, chat1, "otogi", hers.ID, "Alice packs", map[string]string{"user:Bob": "Bob"}, "panel:mihari"); !errors.Is(err, contract.ErrInvalidMemory) {
		t.Errorf("people on the agent's entry: %v", err)
	}
	edited, err := a.Edit(ctx, chat1, "otogi", hers.ID, "Alice packs boxes on 11-20", nil, "panel:mihari")
	if err != nil {
		t.Fatal(err)
	}
	after := h.book(chat1)[1]
	if edited.Text != "Alice packs boxes on 11-20" || after.HalfLife != hers.HalfLife || !after.Reviewed.Equal(hers.Reviewed) || after.Class != hers.Class || after.Source != contract.FromBatch || !after.Updated.Equal(h.now) {
		t.Fatalf("edited %+v, stored %+v", edited, after)
	}
	// The operator's: its text and who it is about.
	if _, err := a.Edit(ctx, chat1, "otogi", m.ID, "Bob owns the chat", map[string]string{"user:Bob": "Bob"}, "panel:mihari"); err != nil {
		t.Fatal(err)
	}
	if e := h.book(chat1)[0]; e.Text != "Bob owns the chat" || e.People["user:Bob"] != "Bob" || len(e.People) != 1 {
		t.Fatalf("edited %+v", e)
	}
	if _, err := a.Edit(ctx, chat1, "otogi", 99, "x", nil, "panel:mihari"); !errors.Is(err, contract.ErrNoMemory) {
		t.Errorf("no such entry: %v", err)
	}

	// Not kept any more, the book is shown, and may only lose entries.
	delete(h.host.lists, [2]string{"otogi", group})
	books, err = a.Books(ctx, chat1)
	if err != nil || len(books) != 1 || books[0].Active || len(books[0].Entries) != 2 {
		t.Fatalf("a book not in use: %+v %v", books, err)
	}
	if _, err := a.Add(ctx, chat1, "otogi", contract.NewMemory{Text: "fine"}, "panel:mihari"); !errors.Is(err, contract.ErrInactiveBook) {
		t.Errorf("add to a book not in use: %v", err)
	}
	if _, err := a.Edit(ctx, chat1, "otogi", m.ID, "x", nil, "panel:mihari"); !errors.Is(err, contract.ErrInactiveBook) {
		t.Errorf("edit in a book not in use: %v", err)
	}
	if err := a.Remove(ctx, chat1, "otogi", hers.ID, "panel:mihari"); err != nil {
		t.Fatal(err)
	}
	if err := a.Remove(ctx, chat1, "otogi", hers.ID, "panel:mihari"); !errors.Is(err, contract.ErrNoMemory) {
		t.Errorf("removed twice: %v", err)
	}
	if b := h.book(chat1); len(b) != 1 || b[0].ID != m.ID {
		t.Fatalf("book %+v", b)
	}

	var actions []string
	for _, r := range h.memoryRecords() {
		p := payloadOf(r)
		if p["by"] == "panel:mihari" {
			actions = append(actions, fmt.Sprint(p["action"]))
		}
	}
	if got := strings.Join(actions, " "); got != "add add delete edit edit delete" {
		t.Errorf("recorded %s", got)
	}
}

// A chat's books are of every account: one of an account other than the
// chat's now is listed as not in use, and its entries may be deleted, by
// their number, but not edited.
func TestMemoryAdminOtherAccounts(t *testing.T) {
	ctx := context.Background()
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0)
	a := memoryAdmin{h.m}
	old := chat1
	old.Account = "old"
	e := memoryEntry{Text: "Alice drinks tea", People: map[string]string{"user:Alice": "Alice"}, Class: "person", HalfLife: 90, Reviewed: h.now, Created: h.now, Updated: h.now}
	if err := h.m.store.keepMemory(ctx, "otogi", old, []memoryChange{{entry: e}}, nil); err != nil {
		t.Fatal(err)
	}
	books, err := a.Books(ctx, chat1)
	if err != nil || len(books) != 2 || books[0].Account != "main" || !books[0].Active || books[1].Account != "old" || books[1].Active || len(books[1].Entries) != 1 {
		t.Fatalf("books %+v %v", books, err)
	}
	id := books[1].Entries[0].ID
	if _, err := a.Edit(ctx, chat1, "otogi", id, "x", nil, "panel:mihari"); !errors.Is(err, contract.ErrInactiveBook) {
		t.Errorf("edit in another account's book: %v", err)
	}
	// The agent keeps a memory of another chat too: the entry is not of it.
	h.host.lists[[2]string{"otogi", "telegram:chat:2"}] = "test"
	other := chat1
	other.Conversation = "chat:2"
	if err := a.Remove(ctx, other, "otogi", id, "panel:mihari"); !errors.Is(err, contract.ErrNoMemory) {
		t.Errorf("removed through another chat: %v", err)
	}
	if err := a.Remove(ctx, chat1, "otogi", id, "panel:mihari"); err != nil {
		t.Fatal(err)
	}
	if b, err := h.m.store.book(ctx, "otogi", old); err != nil || len(b) != 0 {
		t.Fatalf("book %+v %v", b, err)
	}
}

// Who an entry is about is named as the agent is told: the name noted, and
// the one they go by now when namesNow says they were renamed.
func TestMemoryAdminNamesAsTheAgentIsTold(t *testing.T) {
	ctx := context.Background()
	h := newMemoryHarness(t, MemoryConfig{Provider: "mem", Model: "mm", Batch: 20}, 0)
	h.noted(chat1, "Alice drinks tea", map[string]string{"user:Alice": "Alice " + adminMark}, h.now)
	h.noted(chat1, "Bob has a cat", map[string]string{"user:Bob": "Bob"}, h.now)
	h.mustHandle(h.message("Alice", "hi", func(e *otogi.Event) { e.Actor.Name = "Alicia" }))
	h.mustHandle(h.message("Bob", "hi"))
	book := h.book(chat1)
	_, renamed, err := h.m.namesNow(ctx, chat1, book)
	if err != nil || strings.Join(renamed, "; ") != "Alice is now Alicia" {
		t.Fatalf("namesNow says %v %v", renamed, err)
	}
	books, err := memoryAdmin{h.m}.Books(ctx, chat1)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]contract.MemoryPerson{}
	for _, m := range books[0].Entries {
		got[m.People[0].Actor] = m.People[0]
	}
	if p := got["user:Alice"]; p.Noted != "Alice" || p.Name != "Alicia" {
		t.Errorf("renamed: %+v", p)
	}
	if p := got["user:Bob"]; p.Noted != "Bob" || p.Name != "Bob" {
		t.Errorf("not renamed: %+v", p)
	}
}
