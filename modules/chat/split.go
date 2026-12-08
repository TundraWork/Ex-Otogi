package chat

// A profile with split sends its reply a paragraph a message, as people type
// in a chat: the reply's stream closes on its first paragraph, and the rest
// follow as messages of their own, each after a pause as long as typing it
// would take, bounded. Being written, the stream shows the first paragraph
// only, so what a streamed reply showed is never taken back: where the
// reply does not split after all, its close shows the rest.

import (
	"context"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// The split settings a split block leaves unset.
const (
	defaultSplitParts    = 3
	defaultSplitPauseMin = 500 * time.Millisecond
	defaultSplitPauseMax = 3 * time.Second
	// splitPauseChars is how many characters a paragraph has when the pause
	// before it reaches pauseMax.
	splitPauseChars = 100
)

// splitOf is a validated split block.
type splitOf struct {
	maxParts           int
	pauseMin, pauseMax time.Duration // the pause before a paragraph of no characters, and of splitPauseChars or more
}

var (
	// paragraphBreak is a blank line.
	paragraphBreak = regexp.MustCompile(`\n[ \t]*\n`)
	// structured finds a line of code, a table, a list, or a heading: a
	// reply with one reads worse cut apart.
	structured = regexp.MustCompile("(?m)^[ \t]*(```|\\|.*\\||[-*•][ \t]|\\d+[.)][ \t]|\\d+、|#{1,6}[ \t])")
)

// paragraphs is msg as s sends it: a message a paragraph, or msg alone when
// it is not a single text part of 2 to maxParts paragraphs, or has
// formatting, which a paragraph sent as plain text would lose, code, a
// table, a list, or a heading. s may be nil.
func (s *splitOf) paragraphs(msg otogi.Message) []otogi.Message {
	text, ok := s.text(msg)
	if !ok || structured.MatchString(text) {
		return []otogi.Message{msg}
	}
	var parts []otogi.Message
	for _, p := range paragraphBreak.Split(text, -1) {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, otogi.TextMessage(p))
		}
	}
	if len(parts) < 2 || len(parts) > s.maxParts {
		return []otogi.Message{msg}
	}
	return parts
}

// writing is what msg, a reply being written, shows: up to its first blank
// line. s may be nil.
func (s *splitOf) writing(msg otogi.Message) otogi.Message {
	text, ok := s.text(msg)
	if !ok {
		return msg
	}
	if at := paragraphBreak.FindStringIndex(text); at != nil {
		return otogi.TextMessage(strings.TrimSpace(text[:at[0]]))
	}
	return msg
}

// text is msg's text when s may split it: s is set, and msg is a single text
// part without annotations.
func (s *splitOf) text(msg otogi.Message) (string, bool) {
	if s == nil || len(msg.Parts) != 1 || msg.Parts[0].Kind != otogi.PartText || len(msg.Parts[0].Annotations) > 0 {
		return "", false
	}
	return msg.Parts[0].Text, true
}

// pauseBefore is how long s waits before part goes out, as if typing it:
// from pauseMin, rising evenly with its characters to pauseMax at
// splitPauseChars.
func (s *splitOf) pauseBefore(part otogi.Message) time.Duration {
	n := min(utf8.RuneCountInString(part.PlainText()), splitPauseChars)
	return s.pauseMin + (s.pauseMax-s.pauseMin)*time.Duration(n)/splitPauseChars
}

// sleep waits d, or until ctx ends.
func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
