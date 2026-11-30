package bilibili

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	bpi "github.com/Yuelioi/bpi-go/client"
	"github.com/Yuelioi/bpi-go/search"

	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// ark is a QQ shared card's ark_data, as the QQ driver keeps it.
func ark(kind, source, title string) otogi.Extension {
	data := `{"ark_name":"小程序","ark_type":"` + kind + `","fields":{"preview":"https://qq.ugcimg.cn/v1/x/y","source":"` + source + `","title":"` + title + `"},"prompt":"[QQ小程序]` + title + `"}`
	return otogi.Extension{Namespace: "qq", Name: "ark", Version: 1, MediaType: "application/json", Data: []byte(data)}
}

// shared is a message sharing a card, its text as QQ words it.
func shared(x otogi.Extension) otogi.Message {
	msg := otogi.TextMessage("[卡片消息] 小程序\n摘要: [QQ小程序]…")
	msg.Parts[0].Extensions = []otogi.Extension{x}
	return msg
}

// Only a QQ mini-program card from 哔哩哔哩 with a title names a video.
func TestMiniappTitle(t *testing.T) {
	t.Parallel()
	if title, ok := miniappTitle(shared(ark("miniapp", "哔哩哔哩", "Gemini只是在吃鱼...")).Parts[0]); !ok || title != "Gemini只是在吃鱼..." {
		t.Fatalf("Bilibili: %q, %v", title, ok)
	}
	other := ark("miniapp", "哔哩哔哩", "x")
	other.Namespace = "telegram"
	for name, x := range map[string]otogi.Extension{
		"not a mini-program": ark("tuwen", "哔哩哔哩", "x"),
		"a 小黑盒 card":         ark("tuwen", "小黑盒", "男浴室咋有这玩意"),
		"another app":        ark("miniapp", "网易云音乐", "晴天"),
		"no title":           ark("miniapp", "哔哩哔哩", " "),
		"another platform":   other,
		"not JSON":           {Namespace: "qq", Name: "ark", Data: []byte("{")},
	} {
		if title, ok := miniappTitle(shared(x).Parts[0]); ok {
			t.Errorf("%s: %q", name, title)
		}
	}
}

// A shared video counts among a message's videos, in its place, once.
func TestVideosInMiniapp(t *testing.T) {
	t.Parallel()
	msg := shared(ark("miniapp", "哔哩哔哩", "【VRChat】山东家庭教育片"))
	link := otogi.TextMessage("bilibili.com/video/BV1gm4a6yEor")
	link.Parts[0].ID = "link"
	msg.Parts = append(msg.Parts, link.Parts[0], shared(ark("miniapp", "哔哩哔哩", "【VRChat】山东家庭教育片")).Parts[0], shared(ark("miniapp", "哔哩哔哩", "Gemini只是在吃鱼...")).Parts[0])
	msg.Parts[2].ID, msg.Parts[3].ID = "again", "another"
	want := []found{{title: "【VRChat】山东家庭教育片"}, {id: "BV1gm4a6yEor"}, {title: "Gemini只是在吃鱼..."}}
	if got := videosIn(msg, 3); !slices.Equal(got, want) {
		t.Fatalf("%+v, want %+v", got, want)
	}
	if got := videosIn(msg, 1); !slices.Equal(got, want[:1]) {
		t.Fatalf("limit 1: %+v", got)
	}
}

// sharing is a message in the listed group sharing a Bilibili mini-program.
func sharing(title string) otogi.Event {
	e := message("group:G1", "")
	e.Message = shared(ark("miniapp", "哔哩哔哩", title))
	return e
}

// A shared title is searched for, and the one result titled exactly so, on
// the whole first page whatever max_search_results says, gets its card; the
// record names the title and the result's place, and no link.
func TestMiniappCard(t *testing.T) {
	t.Parallel()
	var drawn []card
	m, _, h := newTestModule(t, func(_ context.Context, c card) ([]byte, error) {
		drawn = append(drawn, c)
		return []byte("PNG"), nil
	})
	fake := &fakeSearch{videos: []search.Video{
		{BVID: "BV1XSymzJEYj", Title: "当我找我爸要钱时总是没钱于是."},
		{BVID: "BV1gm4a6yEor", Title: `【<em class="keyword">VRChat</em>】山东家庭教育片`},
		{BVID: "BV1jaYW6LEaQ", Title: "【VRCHAT】山东家庭教育片 合集"},
	}}
	m.search, m.maxResults = fake, 1
	inv := &invocation{}
	if err := m.Handle(context.Background(), sharing("【VRChat】山东家庭教育片"), inv); err != nil {
		t.Fatal(err)
	}
	if fake.asked.Get("keyword") != "【VRChat】山东家庭教育片" {
		t.Fatalf("searched with %v", fake.asked)
	}
	if len(inv.sent) != 1 || inv.keys[0] != "card:BV1gm4a6yEor" || len(drawn) != 1 || drawn[0].ID != "BV1gm4a6yEor" {
		t.Fatalf("sent %v, drawn %+v", inv.keys, drawn)
	}
	r := h.records[0]
	p := r.Payload.(map[string]any)
	if r.Kind != "bilibili.card" || r.Outcome != "ok" || p["miniapp_title"] != "【VRChat】山东家庭教育片" || p["search_rank"] != 2 || p["video"] != "BV1gm4a6yEor" {
		t.Fatalf("record %+v", r)
	}
	if _, ok := p["link"]; ok {
		t.Fatalf("a link on the record: %+v", p)
	}

	inv = &invocation{}
	e := sharing("【VRChat】山东家庭教育片")
	e.Conversation.ID = "group:OTHER"
	if err := m.Handle(context.Background(), e, inv); err != nil || len(inv.sent) != 0 {
		t.Fatalf("unlisted chat: %v, %d sent", err, len(inv.sent))
	}
}

// No result titled so, several, or a failed search: no card, and a record
// saying which.
func TestMiniappWithoutACard(t *testing.T) {
	t.Parallel()
	m, _, h := newTestModule(t, func(context.Context, card) ([]byte, error) { return []byte("PNG"), nil })
	refused := &bpi.APIError{Code: -412, Message: "request was banned"}
	for _, c := range []struct {
		name   string
		search *fakeSearch
		want   map[string]any
	}{
		{"none titled so", &fakeSearch{videos: []search.Video{{BVID: "BV1XSymzJEYj", Title: "Gemini只是在吃鱼"}}},
			map[string]any{"outcome": "skipped", "reason": "no video titled so"}},
		{"several", &fakeSearch{videos: []search.Video{{BVID: "BV1a", Title: "Gemini只是在吃鱼..."}, {BVID: "BV1b", Title: "Gemini只是在吃鱼..."}}},
			map[string]any{"outcome": "skipped", "reason": "several videos titled so", "videos": []string{"BV1a", "BV1b"}}},
		{"search failed", &fakeSearch{err: refused}, map[string]any{"outcome": "error", "step": "search"}},
	} {
		m.search, h.records = c.search, nil
		inv := &invocation{}
		if err := m.Handle(context.Background(), sharing("Gemini只是在吃鱼..."), inv); err != nil || len(inv.sent) != 0 {
			t.Fatalf("%s: %v, %d sent", c.name, err, len(inv.sent))
		}
		if len(h.records) != 1 {
			t.Fatalf("%s: records %+v", c.name, h.records)
		}
		r := h.records[0]
		p := r.Payload.(map[string]any)
		if r.Outcome != c.want["outcome"] || p["miniapp_title"] != "Gemini只是在吃鱼..." {
			t.Fatalf("%s: %+v", c.name, r)
		}
		for k, v := range c.want {
			if k == "outcome" {
				continue
			}
			if got, ok := p[k].([]string); ok {
				if !slices.Equal(got, v.([]string)) {
					t.Fatalf("%s: %s = %v", c.name, k, got)
				}
			} else if p[k] != v {
				t.Fatalf("%s: %s = %v", c.name, k, p[k])
			}
		}
	}
	if p := h.records[0].Payload.(map[string]any); !strings.Contains(p["error"].(string), "risk control") {
		t.Fatalf("search error: %v", p["error"])
	}
}

// A card in words, without Chrome or when it fails, names a shared video's
// ID, which the message that shared it lacks; one for a link does not.
func TestMiniappCardInWords(t *testing.T) {
	t.Parallel()
	for name, render := range map[string]func(context.Context, card) ([]byte, error){
		"no Chrome":      nil,
		"Chrome failing": func(context.Context, card) ([]byte, error) { return nil, errors.New("chrome exited") },
	} {
		m, _, _ := newTestModule(t, render)
		m.search = &fakeSearch{videos: []search.Video{{BVID: "BV1gm4a6yEor", Title: "🔥让银河燃烧吧🔥"}}}
		inv := &invocation{}
		if err := m.Handle(context.Background(), sharing("🔥让银河燃烧吧🔥"), inv); err != nil {
			t.Fatal(err)
		}
		if text := inv.sent[0].PlainText(); !strings.HasSuffix(text, "\nBV1gm4a6yEor") {
			t.Fatalf("%s, shared: %q", name, text)
		}
		inv = &invocation{}
		if err := m.Handle(context.Background(), message("group:G1", "bilibili.com/video/BV1gm4a6yEor"), inv); err != nil {
			t.Fatal(err)
		}
		if text := inv.sent[0].PlainText(); strings.Contains(text, "BV1gm4a6yEor") {
			t.Fatalf("%s, linked: %q", name, text)
		}
	}
}
