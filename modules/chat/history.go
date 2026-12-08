package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// historyTool is the function an agent with history reads the chat's
// messages from before the recent ones it is shown with.
const historyTool = "read_chat"

const (
	// historyAround is how many messages on each side of one read_chat
	// finds by its words or sender come with it.
	historyAround = 1
	// historyBatch is how many messages read_chat reads at once, going
	// back.
	historyBatch = 200
	// historyMinute is how read_chat's times read, in its arguments and in
	// the lines it returns.
	historyMinute = "2006-01-02 15:04"
)

// reader is read_chat in one reply.
type reader struct {
	m  *Module
	p  *profile
	to otogi.Destination
	// before is the oldest of the recent messages the reply was shown, or,
	// when it was shown none, the first message it answers: read_chat
	// reads the messages before it.
	before line
}

func (r *reader) tool() llm.Tool {
	return llm.NewTool(llm.Function{
		Name: historyTool,
		Description: "Read this chat's earlier messages, those before the recent messages you are shown, as far back as the chat is kept: " +
			"by words they contain, by time, by who sent them, or these together. You get them as <msg> elements, as in <chat>, oldest first.",
		Parameters: json.RawMessage(`{"type":"object","properties":{` +
			`"words":{"type":"array","items":{"type":"string"},"description":"words or phrases, any of which a message or a description of its pictures contains; Latin letters match either case"},` +
			`"from":{"type":"string","description":"the earliest minute, as \"2026-12-07 14:00\", in the time the chat shows"},` +
			`"to":{"type":"string","description":"the latest minute, included, as \"2026-12-07 15:30\""},` +
			`"who":{"type":"string","description":"part of the sender's name as the chat shows it"}}}`),
	}, func(ctx context.Context, _ otogi.Event, args json.RawMessage) (any, error) {
		q, err := historyQueryOf(args)
		if err != nil {
			return nil, err
		}
		text, err := r.read(ctx, q)
		if err != nil {
			return nil, err
		}
		return map[string]string{"messages": text}, nil
	})
}

// note ends the agent's turn when there may be messages before the recent
// ones: the chat before the first of them is not in front of it, at that
// line's time. Asked to sum up the results of a test that nine members had
// posted, four of them before her last 100 messages, GLM 5.3 (high) on Eku's
// settings read the chat on 1 of 15 replays with only a line before the
// recent messages saying read_chat reads the earlier ones (as aboutHistory
// says), on 7 of 20 with this note alone, its time a date and minute, and on
// 17 of 30 with both, naming 7 of the nine at the median when it read and 1
// when it did not; of 40 other replies, it read on 1 with both.
func (r *reader) note() string {
	return "(The chat before " + r.before.At.In(time.Local).Format("15:04") + " is not in front of you. Read what you need from it with " + historyTool + ".)"
}

// historyQuery is what one read_chat asks for.
type historyQuery struct {
	words    []string  // any of which a line's text contains, A to Z lowered
	who      string    // what its sender's name contains, A to Z lowered
	from, to time.Time // zero when open
}

// filtered reports whether q picks messages by words or sender, which then
// come with those around them.
func (q historyQuery) filtered() bool { return len(q.words) > 0 || q.who != "" }

// historyQueryOf reads read_chat's arguments.
func historyQueryOf(args json.RawMessage) (historyQuery, error) {
	var in struct {
		Words []string `json:"words"`
		From  *string  `json:"from"`
		To    *string  `json:"to"`
		Who   *string  `json:"who"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return historyQuery{}, fmt.Errorf(`want {"words": [...], "from": ..., "to": ..., "who": ...}: %w`, err)
	}
	var q historyQuery
	if len(in.Words) == 0 && in.From == nil && in.To == nil && in.Who == nil {
		return q, errors.New("give words, from, to, or who")
	}
	for _, w := range in.Words {
		if w == "" {
			return q, errors.New("a word is empty")
		}
		q.words = append(q.words, lowerLatin(w))
	}
	if in.Who != nil {
		if *in.Who == "" {
			return q, errors.New("who is empty")
		}
		q.who = lowerLatin(*in.Who)
	}
	if in.From != nil {
		t, err := time.ParseInLocation(historyMinute, *in.From, time.Local)
		if err != nil {
			return q, errors.New(`from: want a minute as "2026-12-07 14:00"`)
		}
		q.from = t
	}
	if in.To != nil {
		t, err := time.ParseInLocation(historyMinute, *in.To, time.Local)
		if err != nil {
			return q, errors.New(`to: want a minute as "2026-12-07 14:00"`)
		}
		q.to = t.Add(time.Minute - time.Millisecond)
	}
	if !q.from.IsZero() && !q.to.IsZero() && q.from.After(q.to) {
		return q, errors.New("from is after to")
	}
	return q, nil
}

// lowerLatin is s with A to Z lowered, the rest as it is.
func lowerLatin(s string) string {
	return strings.Map(func(c rune) rune {
		if 'A' <= c && c <= 'Z' {
			return c + 'a' - 'A'
		}
		return c
	}, s)
}

// read is what q finds before r.before, newest kept up to the profile's
// lines, as <msg> elements oldest first, dated and without ids:
// those q matches, with those around them when it picks by words or sender,
// a line of "…" between those apart.
func (r *reader) read(ctx context.Context, q historyQuery) (string, error) {
	if q.from.After(r.before.At) {
		return fmt.Sprintf("(Messages from %s on are among the recent ones you are shown.)", minute(q.from)), nil
	}
	var rows []line // every line read, newest first
	kept := map[int]bool{}
	pending := 0 // how many of the next lines go around a match
	more := false
	keep := func(i int) bool {
		if !kept[i] && len(kept) == r.p.history {
			more = true
			return false
		}
		kept[i] = true
		return true
	}
	last := r.before
read:
	for {
		batch, err := r.m.store.linesBack(ctx, r.to, last, q.from, q.to, historyBatch)
		if err != nil {
			return "", err
		}
		for _, l := range batch {
			i := len(rows)
			rows = append(rows, l)
			if !q.filtered() {
				if !keep(i) {
					break read
				}
				continue
			}
			match, err := r.matches(ctx, q, l)
			if err != nil {
				return "", err
			}
			switch {
			case match:
				for j := max(0, i-historyAround); j <= i; j++ {
					if !keep(j) {
						break read
					}
				}
				pending = historyAround
			case pending > 0:
				pending--
				if !keep(i) {
					break read
				}
			}
		}
		if len(batch) < historyBatch {
			break
		}
		last = batch[len(batch)-1]
	}
	if len(kept) == 0 {
		return r.nothing(q), nil
	}
	at := make([]int, 0, len(kept))
	for i := range kept {
		at = append(at, i)
	}
	slices.Sort(at)
	slices.Reverse(at)
	// Shown as the recent messages are, but always dated, and with no IDs:
	// examine_media and resend_media look only among what the request shows.
	view := lineView{described: r.p.Media != nil, limit: r.m.cfg.DescribedText}
	out := make([]string, 0, len(at)+1)
	for n, i := range at {
		if n > 0 && at[n-1] != i+1 {
			out = append(out, "…")
		}
		x, err := r.m.lineMsg(ctx, r.to, rows[i], view)
		if err != nil {
			return "", err
		}
		out = append(out, x.render("msg", time.Time{}, true, false).PlainText())
	}
	if more {
		out = append(out, fmt.Sprintf("(That is the most one read returns: to read on, ask again with to %q.)", minute(rows[at[0]].At)))
	}
	return strings.Join(out, "\n"), nil
}

// matches reports whether l is a line q picks: its sender's name as from
// shows it contains q's who, and its text, or a description of its media,
// one of q's words.
func (r *reader) matches(ctx context.Context, q historyQuery, l line) (bool, error) {
	_, agent, shown, err := r.m.said(ctx, r.to, l)
	if err != nil {
		return false, err
	}
	if q.who != "" {
		who := r.m.plainName(r.to.Platform, l.ActorID, l.ActorName)
		if agent != nil {
			who = agent.title()
		}
		if !strings.Contains(lowerLatin(who), q.who) {
			return false, nil
		}
	}
	if len(q.words) == 0 {
		return true, nil
	}
	text := lowerLatin(r.m.lineText(ctx, r.to, shown, r.p.Media != nil))
	return slices.ContainsFunc(q.words, func(w string) bool { return strings.Contains(text, w) }), nil
}

// nothing says that q found nothing, and up to when it read.
func (r *reader) nothing(q historyQuery) string {
	upTo := "before " + minute(r.before.At)
	if !q.to.IsZero() && q.to.Before(r.before.At) {
		upTo = "up to " + minute(q.to)
	}
	since := ""
	if !q.from.IsZero() {
		since = " from " + minute(q.from)
	}
	return "(No message" + since + " " + upTo + " matches.)"
}

// sooner reports whether a comes before b in the transcript: by time, and
// then source ID, as the recent messages and read_chat split it.
func sooner(a, b line) bool {
	return a.At.Before(b.At) || a.At.Equal(b.At) && a.SourceID < b.SourceID
}

// minute is t as read_chat reads and writes times.
func minute(t time.Time) string { return t.In(time.Local).Format(historyMinute) }
