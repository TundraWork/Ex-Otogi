package chat

import (
	"context"
	"slices"
	"strings"

	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// mentionRule tells agents how to @ someone, and that a reply needs none:
// else the name an agent may start each reply with becomes an @ that
// notifies its bearer every time (EXO-78).
const mentionRule = "Writing @ and someone's name as it appears notifies them: use it only to call someone in, never in an ordinary reply."

// mentionNames is whom a reply in a group may @: each name a request showed
// a sender by, and the senders of that name. A name two senders share
// mentions neither.
type mentionNames map[string][]string

// mentionNamesOf is the names of senders on platform: the name the platform
// gives each, without marks, as nameOf shows it, and the one the people
// list gives, so a changed list applies at once.
func (m *Module) mentionNamesOf(platform otogi.PlatformID, senders []sender) mentionNames {
	names := mentionNames{}
	add := func(name, id string) {
		if name == "" || id == "" || slices.Contains(names[name], id) {
			return
		}
		names[name] = append(names[name], id)
	}
	for _, s := range senders {
		add(withoutOperatorMark(s.shown), s.id)
		if p, ok := m.known(platform, s.id); ok {
			add(p.name, s.id)
		}
	}
	return names
}

// threadSenders is who sent the user turns of path, a thread the reply
// continues: the request shows them, while the recent chat leaves their
// messages out. Each is looked up among lines, the recent chat read before
// it left them out, and else in the transcript; one pruned from it is not
// found. The account's own lines are not senders.
func (m *Module) threadSenders(ctx context.Context, to otogi.Destination, path []storedTurn, lines []line) ([]sender, error) {
	var out []sender
	for _, t := range path {
		if t.SourceID == "" {
			continue
		}
		i := slices.IndexFunc(lines, func(l line) bool { return l.SourceID == t.SourceID })
		var l line
		if i >= 0 {
			l = lines[i]
		} else {
			found, ok, err := m.store.message(ctx, to, t.SourceID)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			l = found
		}
		if !l.Outgoing {
			out = append(out, sender{l.ActorID, l.ActorName, l.ActorRole})
		}
	}
	return out, nil
}

// mentionRecord is an @ a reply made, as chat.reply has it.
type mentionRecord struct {
	Name string `json:"name"`
	User string `json:"user"`
}

// mentions is what the @s of a reply's messages did: those made, and the
// names left as text because more than one sender has them.
type mentions struct {
	made      []mentionRecord
	ambiguous []string
}

func (ms *mentions) add(o mentions) {
	ms.made = append(ms.made, o.made...)
	ms.ambiguous = append(ms.ambiguous, o.ambiguous...)
}

// mark is msg with each @ followed by a name of one sender marked as a
// mention of them, the longest name that follows; an @ in code, a link, or
// a mention already is left. msg itself is not changed: its parts may be
// the thread's turns', so the marked parts are copies.
func (names mentionNames) mark(msg otogi.Message) (otogi.Message, mentions) {
	var found mentions
	if len(names) == 0 {
		return msg, found
	}
	var parts []otogi.Part // a copy, once a part is marked
	for i, p := range msg.Parts {
		if p.Kind != otogi.PartText {
			continue
		}
		added := names.find(p.Text, p.Annotations, &found)
		if len(added) == 0 {
			continue
		}
		if parts == nil {
			parts = slices.Clone(msg.Parts)
		}
		parts[i].Annotations = append(slices.Clone(p.Annotations), added...)
	}
	if parts != nil {
		msg.Parts = parts
	}
	return msg, found
}

// find is the mentions of text, which has annotations, for mark.
func (names mentionNames) find(text string, annotations []otogi.Annotation, found *mentions) []otogi.Annotation {
	var added []otogi.Annotation
	for i := 0; i < len(text); {
		at := strings.IndexByte(text[i:], '@')
		if at < 0 {
			break
		}
		at += i
		i = at + 1
		if slices.ContainsFunc(annotations, func(a otogi.Annotation) bool { return inMarkup(a) && a.Offset <= at && at < a.Offset+a.Length }) {
			continue
		}
		name := ""
		for n := range names {
			if len(n) > len(name) && strings.HasPrefix(text[at+1:], n) {
				name = n
			}
		}
		if name == "" {
			continue
		}
		i = at + 1 + len(name)
		if ids := names[name]; len(ids) == 1 {
			added = append(added, otogi.Annotation{Offset: at, Length: 1 + len(name), Kind: otogi.AnnotationMention, Target: ids[0]})
			found.made = append(found.made, mentionRecord{Name: name, User: ids[0]})
		} else {
			found.ambiguous = append(found.ambiguous, name)
		}
	}
	return added
}

// inMarkup reports whether a is markup an @ in which is not a mention to
// make: code, a code block, a link, or a mention already.
func inMarkup(a otogi.Annotation) bool {
	switch a.Kind {
	case otogi.AnnotationCode, otogi.AnnotationPreformatted, otogi.AnnotationLink, otogi.AnnotationMention:
		return true
	}
	return false
}
