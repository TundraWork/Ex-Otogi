package bilibili

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

var (
	// videoLink matches a video page: bilibili.com/video/BV1xx411c7mD or
	// /video/av170001, on www., m., or no subdomain.
	videoLink = regexp.MustCompile(`(?i)(?:https?://)?(?:www\.|m\.)?bilibili\.com/video/(BV[0-9A-Za-z]{10}|av\d+)\b`)
	// shortLink matches a share link, which redirects to the page.
	shortLink = regexp.MustCompile(`(?i)(?:https?://)?(?:b23\.tv|bili2233\.cn)/([0-9A-Za-z]+)\b`)
)

// found is a video named in a message: its ID, a short link to resolve, or
// the title of a video shared as a QQ mini-program, to search for.
type found struct {
	id    string // BV… or av…, empty until a short link is resolved or a title found
	short string // https://b23.tv/…
	title string // a QQ mini-program share's
}

// videosIn lists the first limit videos a message names, in the order they
// appear and without repeats: in its text, behind formatted links, and
// shared as QQ mini-programs.
func videosIn(msg otogi.Message, limit int) []found {
	type at struct {
		part, offset int
		f            found
	}
	var all []at
	for i, p := range msg.Parts {
		if p.Kind != otogi.PartText {
			continue
		}
		if title, ok := miniappTitle(p); ok {
			all = append(all, at{i, 0, found{title: title}})
		}
		for _, m := range matches(p.Text) {
			all = append(all, at{i, m.offset, m.found})
		}
		for _, a := range p.Annotations {
			if a.Kind == otogi.AnnotationLink && a.Target != "" {
				for _, m := range matches(a.Target) {
					all = append(all, at{i, a.Offset, m.found})
				}
			}
		}
	}
	slices.SortStableFunc(all, func(a, b at) int { return cmp.Or(a.part-b.part, a.offset-b.offset) })
	var out []found
	seen := map[string]bool{}
	for _, a := range all {
		key := strings.ToLower(a.f.id+a.f.short) + a.f.title
		if !seen[key] && len(out) < limit {
			seen[key] = true
			out = append(out, a.f)
		}
	}
	return out
}

// match is a video or share link found in text, at its byte offset.
type match struct {
	found
	offset int
}

// matches finds video and share links in text.
func matches(text string) []match {
	var all []match
	for _, m := range videoLink.FindAllStringSubmatchIndex(text, -1) {
		all = append(all, match{found{id: normalize(text[m[2]:m[3]])}, m[0]})
	}
	for _, m := range shortLink.FindAllStringSubmatchIndex(text, -1) {
		code := text[m[2]:m[3]]
		f := found{short: "https://b23.tv/" + code}
		if strings.HasPrefix(strings.ToUpper(code), "BV") && len(code) == 12 {
			f = found{id: normalize(code)} // b23.tv/BV… names the video itself
		}
		all = append(all, match{f, m[0]})
	}
	return all
}

// normalize writes a video ID as Bilibili does: BV with its case kept (it
// is case-sensitive after the prefix), av in lower case.
func normalize(id string) string {
	if strings.HasPrefix(strings.ToLower(id), "av") {
		return strings.ToLower(id)
	}
	return "BV" + id[2:]
}

// idIn finds the video a resolved short link points to.
func idIn(u string) (string, bool) {
	m := videoLink.FindStringSubmatch(u)
	if m == nil {
		return "", false
	}
	return normalize(m[1]), true
}
