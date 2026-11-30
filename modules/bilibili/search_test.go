package bilibili

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	bpi "github.com/Yuelioi/bpi-go/client"
	"github.com/Yuelioi/bpi-go/search"
)

// fakeSearch stands in for bpi-go's search, where the module meets it
// rather than at HTTP, so the tests need not fake the requests bpi-go makes
// to sign a search: it notes the query it was asked for and answers with
// videos, or err.
type fakeSearch struct {
	asked  url.Values
	videos []search.Video
	err    error
}

func (f *fakeSearch) Videos(_ context.Context, p search.VideoParams) (search.Data[[]search.Video], error) {
	q, err := p.EncodeQuery()
	if err != nil {
		return search.Data[[]search.Video]{}, err
	}
	f.asked = q
	if f.err != nil || f.videos == nil {
		return search.Data[[]search.Video]{}, f.err
	}
	return search.Data[[]search.Video]{Result: &f.videos}, nil
}

// Titles lose the highlighting around the words searched for, and read as
// their HTML entities stand for.
func TestPlain(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		`【<em class="keyword">VRChat</em>】山东家庭教育片`: "【VRChat】山东家庭教育片",
		`<em class="keyword">Gemini</em>只是在吃鱼...`:  "Gemini只是在吃鱼...",
		`猫 &amp; 狗 &lt;3 &quot;好&quot;`:            `猫 & 狗 <3 "好"`,
		"no markup":                                "no markup",
	} {
		if got := plain(in); got != want {
			t.Errorf("plain(%q) = %q, want %q", in, got, want)
		}
	}
}

// The search asks for videos, the first page by relevance, for the query
// trimmed, and gives the first videos found, as many as the setting allows,
// in plain words, best match first.
func TestSearchTool(t *testing.T) {
	t.Parallel()
	m, _, h := newTestModule(t, nil)
	published := time.Date(2026, 10, 13, 19, 16, 0, 0, china).Unix()
	fake := &fakeSearch{videos: []search.Video{
		{BVID: "BV1sHpr6UE3v", Title: `【<em class="keyword">VRChat</em>】山东家庭教育片`, Author: "Gosick維包", PublishTime: uint64(published), Duration: "3:05", Play: 12345},
		{BVID: "", Title: "not a video"},
		{BVID: "BV1XSymzJEYj", Title: "当我找我爸要钱时总是没钱于是.", Author: "可爱穗吖", PublishTime: uint64(published), Duration: "0:42", Play: 7},
		{BVID: "BV1sj1KzRELy", Title: "past the limit", Author: "B丫767", PublishTime: uint64(published), Duration: "1:00", Play: 1},
	}}
	m.search, m.maxResults = fake, 2
	got, err := call(t, h, "bilibili_search", `{"query": "  【VRChat】山东家庭教育片 "}`)
	if err != nil {
		t.Fatal(err)
	}
	if q := fake.asked; q.Get("keyword") != "【VRChat】山东家庭教育片" || q.Get("search_type") != "video" || q.Get("page") != "1" || q.Get("order") != string(search.OrderTotalRank) {
		t.Fatalf("searched with %v", q)
	}
	a := got.(searchAnswer)
	want := []hitAnswer{
		{ID: "BV1sHpr6UE3v", Title: "【VRChat】山东家庭教育片", Uploader: "Gosick維包", Published: "2026-10-13 19:16 (UTC+8)", Length: "3:05", Views: 12345},
		{ID: "BV1XSymzJEYj", Title: "当我找我爸要钱时总是没钱于是.", Uploader: "可爱穗吖", Published: "2026-10-13 19:16 (UTC+8)", Length: "0:42", Views: 7},
	}
	if a.Query != "【VRChat】山东家庭教育片" || len(a.Videos) != len(want) || a.Videos[0] != want[0] || a.Videos[1] != want[1] || a.Note != "" {
		t.Fatalf("%+v", a)
	}
}

// Nothing found is said so, with an empty list; a blank query, a refusal,
// and a failure are errors the agent reads.
func TestSearchToolFindsNothingOrFails(t *testing.T) {
	t.Parallel()
	m, _, h := newTestModule(t, nil)
	m.search = &fakeSearch{videos: []search.Video{}}
	got, err := call(t, h, "bilibili_search", `{"query": "zzzz"}`)
	if a, _ := got.(searchAnswer); err != nil || a.Videos == nil || len(a.Videos) != 0 || a.Note != "no videos found" {
		t.Fatalf("nothing found: %+v, %v", got, err)
	}
	m.search = &fakeSearch{}
	if got, err := call(t, h, "bilibili_search", `{"query": "zzzz"}`); err != nil || got.(searchAnswer).Note != "no videos found" {
		t.Fatalf("no result list: %+v, %v", got, err)
	}
	if _, err := call(t, h, "bilibili_search", `{"query": "  "}`); err == nil || !strings.Contains(err.Error(), "give keywords") {
		t.Fatalf("blank: %v", err)
	}
	m.search = &fakeSearch{err: &bpi.APIError{Code: -412, Message: "request was banned"}}
	if _, err := call(t, h, "bilibili_search", `{"query": "zzzz"}`); err == nil || !strings.Contains(err.Error(), "refused the search as risk control") {
		t.Fatalf("risk control: %v", err)
	}
	m.search = &fakeSearch{err: &bpi.HTTPError{StatusCode: 412}}
	if _, err := call(t, h, "bilibili_search", `{"query": "zzzz"}`); err == nil || !strings.Contains(err.Error(), "refused the search as risk control") {
		t.Fatalf("HTTP 412: %v", err)
	}
	failed := errors.New("connection reset")
	m.search = &fakeSearch{err: failed}
	if _, err := call(t, h, "bilibili_search", `{"query": "zzzz"}`); !errors.Is(err, failed) || !strings.Contains(err.Error(), "Bilibili search failed") {
		t.Fatalf("failed: %v", err)
	}
}

// A real search, when OTOGI_BILIBILI_LIVE is set: videos come back, with
// IDs and titles in plain words.
func TestSearchLive(t *testing.T) {
	if os.Getenv("OTOGI_BILIBILI_LIVE") == "" {
		t.Skip("set OTOGI_BILIBILI_LIVE to search Bilibili")
	}
	m, err := New(Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	hits, err := searchVideos(ctx, m.search, "VRChat")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 {
		t.Fatal("no videos found")
	}
	for _, h := range hits {
		if !bareID.MatchString(h.ID) || h.Title == "" || strings.Contains(h.Title, "<em") || h.Published == 0 {
			t.Errorf("%+v", h)
		}
	}
	t.Logf("%d videos, first %s %q by %s", len(hits), hits[0].ID, hits[0].Title, hits[0].Uploader)
}
