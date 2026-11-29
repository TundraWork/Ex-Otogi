package management

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TundraWork/Ex-Otogi/pkg/chat"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// fakeMemory keeps one book of telegram:chat:1 and notes what was asked of
// it, and by whom.
type fakeMemory struct {
	active bool
	book   []chat.Memory
	calls  []string
}

var memoryChat = otogi.Destination{Platform: "telegram", Account: "main", Conversation: "chat:1"}

func (f *fakeMemory) Books(_ context.Context, to otogi.Destination) ([]chat.MemoryBook, error) {
	if to != memoryChat {
		return nil, nil
	}
	return []chat.MemoryBook{{Agent: "eku", Title: "艾可", Account: "main", Active: f.active, Entries: f.book}}, nil
}

func (f *fakeMemory) find(to otogi.Destination, agent string, id int64) (int, error) {
	if to != memoryChat || agent != "eku" {
		return 0, chat.ErrNoBook
	}
	for i, m := range f.book {
		if m.ID == id {
			return i, nil
		}
	}
	return 0, chat.ErrNoMemory
}

func (f *fakeMemory) Add(_ context.Context, to otogi.Destination, agent string, m chat.NewMemory, by string) (chat.Memory, error) {
	f.calls = append(f.calls, "add "+by)
	if to != memoryChat || agent != "eku" {
		return chat.Memory{}, chat.ErrNoBook
	}
	if !f.active {
		return chat.Memory{}, chat.ErrInactiveBook
	}
	if strings.TrimSpace(m.Text) == "" {
		return chat.Memory{}, chat.ErrInvalidMemory
	}
	out := chat.Memory{ID: 9, Text: m.Text, Source: chat.FromPanel, AddedBy: by}
	for id, name := range m.People {
		out.People = append(out.People, chat.MemoryPerson{Actor: id, Noted: name, Name: name})
	}
	f.book = append(f.book, out)
	return out, nil
}

func (f *fakeMemory) Edit(_ context.Context, to otogi.Destination, agent string, id int64, text string, people map[string]string, by string) (chat.Memory, error) {
	f.calls = append(f.calls, "edit "+by)
	i, err := f.find(to, agent, id)
	if err != nil {
		return chat.Memory{}, err
	}
	if !f.active {
		return chat.Memory{}, chat.ErrInactiveBook
	}
	if people != nil && f.book[i].Source != chat.FromPanel {
		return chat.Memory{}, chat.ErrInvalidMemory
	}
	f.book[i].Text = text
	return f.book[i], nil
}

func (f *fakeMemory) Remove(_ context.Context, to otogi.Destination, agent string, id int64, by string) error {
	f.calls = append(f.calls, "remove "+by)
	i, err := f.find(to, agent, id)
	if err != nil {
		return err
	}
	f.book = append(f.book[:i], f.book[i+1:]...)
	return nil
}

func TestMemoryRoutes(t *testing.T) {
	ctx := context.Background()
	l := openLog(t)
	e := otogi.Event{ID: "e-1", Platform: "telegram", Account: "main", Action: otogi.ActionMessageCreated, Message: otogi.TextMessage("hi"),
		Conversation: otogi.Conversation{ID: "chat:1", Kind: otogi.ConversationGroup, Title: "Friends"}}
	l.Record(ctx, otogi.Record{At: time.Now(), Kind: "event.received", Component: "kernel", Event: e.ID, Platform: e.Platform, Account: e.Account, Conversation: e.Conversation.ID, Payload: e})
	at := time.Unix(1000, 0).UTC()
	fake := &fakeMemory{active: true, book: []chat.Memory{
		{ID: 1, Text: "Alice drinks tea", People: []chat.MemoryPerson{{Actor: "user:A", Noted: "Alice", Name: "Alicia"}}, Class: "person", Source: chat.FromBatch, Noted: at, Updated: at, Clarity: 0.8, Forgets: at.Add(time.Hour)},
		{ID: 2, Text: "The chat calls the bot ds", Source: chat.FromPanel, AddedBy: "mihari", Noted: at, Updated: at},
	}}
	running := true
	handler, err := newHandler(ServerConfig{Token: "secret", Events: l, Status: func(context.Context) Status { return Status{} },
		Ready: func() bool { return true }, Shutdown: func() {},
		Memory: func() (chat.MemoryAdmin, bool) { return fake, running }})
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer secret")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	const base = "/api/modules/chat/memory/telegram:chat:1"
	for _, c := range []struct {
		method, path, body string
		code               int
		contains           string
	}{
		{"GET", base, "", 200, `{"books":[{"agent":"eku","title":"艾可","account":"main","active":true,"entries":[{"id":1,"text":"Alice drinks tea","people":[{"actor":"user:A","noted":"Alice","name":"Alicia"}],"class":"person","source":"batch","noted_at":"1970-01-01T00:16:40Z","updated_at":"1970-01-01T00:16:40Z","clarity":0.8,"forgets_at":"1970-01-01T01:16:40Z"},{"id":2,"text":"The chat calls the bot ds","people":[],"source":"panel","added_by":"mihari","noted_at":"1970-01-01T00:16:40Z","updated_at":"1970-01-01T00:16:40Z"}]}]}`},
		{"GET", "/api/modules/chat/memory/telegram:chat:2", "", 404, "the bot has not seen chat telegram:chat:2"},
		{"GET", "/api/modules/chat/memory/nonsense", "", 400, "want <platform>:<conversation>"},
		{"POST", base + "/eku", `{"text":"Bob is new","people":{"user:B":"Bob"}}`, 201, `"people":[{"actor":"user:B","noted":"Bob","name":"Bob"}],"source":"panel","added_by":"management API"`},
		{"POST", base + "/eku", `{"text":" "}`, 422, "invalid memory"},
		{"POST", base + "/nobody", `{"text":"x"}`, 404, "no such memory book"},
		{"PATCH", base + "/eku/1", `{"text":"Alice drinks green tea"}`, 200, `"text":"Alice drinks green tea"`},
		{"PATCH", base + "/eku/1", `{"text":"x","people":{"user:B":"Bob"}}`, 422, "invalid memory"},
		{"PATCH", base + "/eku/7", `{"text":"x"}`, 404, "no such memory"},
		{"DELETE", base + "/eku/1", "", 204, ""},
		{"DELETE", base + "/eku/1", "", 404, "there is no memory 1 in eku's book of telegram:chat:1"},
	} {
		rec := do(c.method, c.path, c.body)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.contains) {
			t.Errorf("%s %s: %d %s, want %d with %s", c.method, c.path, rec.Code, rec.Body, c.code, c.contains)
		}
	}
	fake.active = false
	if rec := do("POST", base+"/eku", `{"text":"x"}`); rec.Code != http.StatusConflict {
		t.Errorf("add to a book not in use: %d %s", rec.Code, rec.Body)
	}
	if rec := do("DELETE", base+"/eku/2", ""); rec.Code != http.StatusNoContent {
		t.Errorf("delete from a book not in use: %d %s", rec.Code, rec.Body)
	}
	want := "add management API, add management API, add management API, edit management API, edit management API, edit management API, remove management API, remove management API, add management API, remove management API"
	if got := strings.Join(fake.calls, ", "); got != want {
		t.Errorf("calls:\n%s\nwant\n%s", got, want)
	}
	running = false
	if rec := do("GET", base, ""); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "the chat module is not running") {
		t.Errorf("not running: %d %s", rec.Code, rec.Body)
	}
}
