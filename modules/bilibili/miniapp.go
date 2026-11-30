package bilibili

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// QQ shares a Bilibili video as a mini-program card that names the video
// only by its title: no link, no ID, no uploader. The QQ driver keeps the
// card's data as the extension "ark" of its text, as QQ sent it, since
// pkg/otogi has no part for a card from an app with no link; this file is
// the only place that reads it. The video is found by searching for the
// title and taking the one result titled exactly so.

// miniappTitle is the title of the Bilibili video a QQ mini-program card in
// p shares, if p carries one.
func miniappTitle(p otogi.Part) (string, bool) {
	for _, x := range p.Extensions {
		if x.Namespace != "qq" || x.Name != "ark" {
			continue
		}
		var ark struct {
			Type   string `json:"ark_type"`
			Fields struct {
				Source string `json:"source"`
				Title  string `json:"title"`
			} `json:"fields"`
		}
		if json.Unmarshal(x.Data, &ark) != nil || ark.Type != "miniapp" || ark.Fields.Source != "哔哩哔哩" {
			continue
		}
		if title := strings.TrimSpace(ark.Fields.Title); title != "" {
			return title, true
		}
	}
	return "", false
}

// titled is the video a search finds for a shared title: the one result
// titled exactly so on the first page, and its place there (1 for the
// first). None, or several, find no video; several are listed.
func (m *Module) titled(ctx context.Context, title string) (id string, rank int, several []string, err error) {
	hits, err := searchVideos(ctx, m.search, title)
	if err != nil {
		return "", 0, nil, err
	}
	for i, h := range hits {
		if h.Title == title {
			if id == "" {
				id, rank = h.ID, i+1
			}
			several = append(several, h.ID)
		}
	}
	if len(several) > 1 {
		return "", 0, several, nil
	}
	return id, rank, nil, nil
}
