package bilibili

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"regexp"

	bpi "github.com/Yuelioi/bpi-go/client"
	"github.com/Yuelioi/bpi-go/search"
)

// Searching goes through bpi-go, a third-party library: Bilibili's search
// wants its requests signed, and how is the library's to know, not this
// repository's. Only its client and search packages are imported.

// videoSearch is the part of bpi-go's search client the module uses, so
// tests can stand in for it.
type videoSearch interface {
	Videos(ctx context.Context, params search.VideoParams) (search.Data[[]search.Video], error)
}

// newVideoSearch is bpi-go's search, sending through hc, without a login.
func newVideoSearch(hc *http.Client) (videoSearch, error) {
	c, err := bpi.NewClient(bpi.WithHTTPClient(hc))
	if err != nil {
		return nil, err
	}
	return search.NewClient(c), nil
}

// hit is one video a search found.
type hit struct {
	ID        string
	Title     string // without the highlighting of the words searched for
	Uploader  string
	Published int64 // Unix seconds
	Length    string
	Views     uint64
}

// highlight is the markup Bilibili puts around the words searched for.
var highlight = regexp.MustCompile(`<[^>]*>`)

// plain is a title Bilibili gave in a search result, as it reads.
func plain(title string) string { return html.UnescapeString(highlight.ReplaceAllString(title, "")) }

// searchError is a search Bilibili refused or failed.
type searchError struct {
	risk bool // refused as risk control
	err  error
}

func (e *searchError) Error() string {
	if e.risk {
		return fmt.Sprintf("Bilibili refused the search as risk control; try again later (%v)", e.err)
	}
	return fmt.Sprintf("Bilibili search failed: %v", e.err)
}

func (e *searchError) Unwrap() error { return e.err }

// searchVideos is the first page of videos Bilibili finds for query, best
// match first.
func searchVideos(ctx context.Context, s videoSearch, query string) ([]hit, error) {
	params, err := search.NewVideoParams(query)
	if err != nil {
		return nil, err
	}
	d, err := s.Videos(ctx, params)
	if err != nil {
		return nil, &searchError{risk: bpi.IsRiskControl(err), err: err}
	}
	if d.Result == nil {
		return nil, nil
	}
	hits := make([]hit, 0, len(*d.Result))
	for _, v := range *d.Result {
		if v.BVID == "" {
			continue
		}
		hits = append(hits, hit{ID: v.BVID, Title: plain(v.Title), Uploader: v.Author, Published: int64(v.PublishTime), Length: v.Duration, Views: v.Play})
	}
	return hits, nil
}
