package management

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TundraWork/Ex-Otogi/pkg/media"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// noModules serves the chat routes, which read no module. The interface is
// embedded by another name: one of its methods is called Modules.
type noModules struct{ modulesAPI }

type modulesAPI = Modules

func (noModules) Allowlists() []AllowedChat { return nil }

// fakeDescriber keeps pictures and descriptions by the md5 a part gives:
// "kept" has both, "gone" a description and no picture, "elsewhere" is in
// a chat not on its describe list, and "broken" cannot be read. It keeps
// them for the test's chat only, as the media module keeps each for the
// chats it was seen in, and fails for any other.
type fakeDescriber struct {
	media.Describer
	lookupErr error
}

// chatOf checks from is the test's chat, by what the media module tells
// chats apart by: the platform and conversation.
func chatOf(from otogi.Destination) error {
	if from.Platform != "qq" || from.Conversation != "group:G1" {
		return fmt.Errorf("asked about %s:%s, not qq:group:G1", from.Platform, from.Conversation)
	}
	return nil
}

func (f *fakeDescriber) Original(_ context.Context, from otogi.Destination, m otogi.Media) (otogi.Media, error) {
	if err := chatOf(from); err != nil {
		return otogi.Media{}, err
	}
	switch string(m.Hashes[0].Value) {
	case "kept":
		m.MediaType, m.Source = "image/png", otogi.MediaSource{Kind: otogi.MediaSourceInline, Inline: []byte("KEPT")}
		return m, nil
	case "elsewhere":
		return otogi.Media{}, media.ErrNotAllowed
	case "broken":
		return otogi.Media{}, errors.New("disk I/O error")
	}
	return otogi.Media{}, media.ErrNotKept
}

func (f *fakeDescriber) Lookup(_ context.Context, from otogi.Destination, m otogi.Media) (media.Description, bool, error) {
	if err := chatOf(from); err != nil {
		return media.Description{}, false, err
	}
	if f.lookupErr != nil {
		return media.Description{}, false, f.lookupErr
	}
	switch string(m.Hashes[0].Value) {
	case "kept":
		return media.Description{Kind: media.KindMeme, Summary: "一只猫", Text: "喵\n喵"}, true, nil
	case "gone":
		return media.Description{Kind: media.KindPhoto, Summary: "一张街景"}, true, nil
	}
	return media.Description{}, false, nil
}

// The chat media route serves the picture the media module keeps before
// asking the platform, whose links expire; when neither has it, a 404 says
// why for both, and a database the module cannot read is a 500, with no
// fetch. The message list carries the module's descriptions.
func TestChatMediaKeptAndDescribed(t *testing.T) {
	l := openLog(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	picture := func(digest, url string) otogi.Message {
		return otogi.Message{Roots: []otogi.PartID{"attachment-0"}, Parts: []otogi.Part{{ID: "attachment-0", Kind: otogi.PartMedia, Media: &otogi.Media{
			Role: otogi.MediaImage, MediaType: "image/jpeg", Hashes: []otogi.MediaHash{{Algorithm: "md5", Value: []byte(digest)}},
			Source: otogi.MediaSource{Kind: otogi.MediaSourceExternal, URL: url},
		}}}}
	}
	sources := []string{"kept", "gone-live", "gone", "elsewhere", "broken", "text"}
	for i, source := range sources {
		msg := otogi.TextMessage("hi")
		if source != "text" {
			digest, url, _ := strings.Cut(source, "-")
			msg = picture(digest, "https://media.example/"+url)
		}
		e := otogi.Event{ID: otogi.EventID("e-" + source), SourceID: otogi.SourceEventID(source), Platform: "qq", Account: "eku", Action: otogi.ActionMessageCreated,
			Conversation: otogi.Conversation{ID: "group:G1", Kind: otogi.ConversationGroup}, Actor: otogi.Actor{ID: "user:U1"}, Message: msg}
		l.Record(ctx, otogi.Record{At: at.Add(time.Duration(i) * time.Second), Kind: "event.received", Component: "kernel", Event: e.ID,
			Platform: e.Platform, Account: e.Account, Conversation: e.Conversation.ID, Payload: e})
	}
	messages, _, err := l.ChatMessages(ctx, "qq", "group:G1", 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	for _, m := range messages {
		ids[m.Source] = m.ID
	}

	describer, running := &fakeDescriber{}, true
	var fetched []string
	handler, err := newHandler(ServerConfig{Token: "secret", Events: l, Status: func(context.Context) Status { return Status{} },
		Ready: func() bool { return true }, Shutdown: func() {}, Modules: noModules{},
		Media: func(_ context.Context, _ otogi.Destination, src otogi.MediaSource) ([]byte, error) {
			fetched = append(fetched, src.URL)
			if strings.HasSuffix(src.URL, "/live") {
				return []byte("LIVE"), nil
			}
			return nil, errors.New("qq: fetch media: HTTP 400: download url has expired")
		},
		Describer: func() (media.Describer, bool) { return describer, running }})
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer secret")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	picturePath := func(source string) string {
		return fmt.Sprintf("/api/chats/qq:group:G1/media/%d/attachment-0", ids[source])
	}

	for _, c := range []struct {
		source  string
		running bool
		code    int
		body    string // the body, or for an error what its detail says
		fetch   bool
	}{
		{"kept", true, 200, "KEPT", false},
		{"gone-live", true, 200, "LIVE", true},
		{"gone", true, 404, "download url has expired), and the media module did not keep it.", true},
		{"elsewhere", true, 404, "the media module does not describe this chat", true},
		{"gone", false, 404, "and the media module is not running.", true},
		{"gone-live", false, 200, "LIVE", true},
		{"broken", true, 500, "read the picture the media module keeps: disk I/O error", false},
	} {
		running, fetched = c.running, nil
		rec := get(picturePath(c.source))
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.body) || (len(fetched) > 0) != c.fetch {
			t.Errorf("%s (running %v): %d %s, fetched %v; want %d with %q, fetch %v", c.source, c.running, rec.Code, rec.Body, fetched, c.code, c.body, c.fetch)
		}
		if c.source == "kept" && rec.Header().Get("Content-Type") != "image/png" {
			t.Errorf("kept: Content-Type %q, want the kept picture's", rec.Header().Get("Content-Type"))
		}
	}

	list := func() (int, map[string]map[string]MediaDescription, string) {
		rec := get("/api/chats/qq:group:G1/messages")
		var out struct {
			Messages []struct {
				Source       string                      `json:"source"`
				Descriptions map[string]MediaDescription `json:"descriptions"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		by := map[string]map[string]MediaDescription{}
		for _, m := range out.Messages {
			by[m.Source] = m.Descriptions
		}
		return rec.Code, by, rec.Body.String()
	}
	running = true
	code, by, body := list()
	if code != 200 || by["kept"]["attachment-0"] != (MediaDescription{Summary: "一只猫", Text: "喵\n喵"}) || by["gone"]["attachment-0"] != (MediaDescription{Summary: "一张街景"}) ||
		by["text"] != nil || by["elsewhere"] != nil {
		t.Errorf("descriptions: %d %+v", code, by)
	}
	if strings.Count(body, `"descriptions"`) != 3 || strings.Contains(body, `"text":""`) || strings.Contains(body, `"meme"`) || strings.Contains(body, `"photo"`) {
		t.Errorf("descriptions are given only where there are some, without an empty text or the kind: %s", body)
	}
	running = false
	if code, _, body = list(); code != 200 || strings.Contains(body, `"descriptions"`) {
		t.Errorf("with the media module not running: %d %s", code, body)
	}
	running, describer.lookupErr = true, errors.New("disk I/O error")
	if code, _, body = list(); code != 500 || !strings.Contains(body, "disk I/O error") {
		t.Errorf("a lookup that fails: %d %s", code, body)
	}
}
