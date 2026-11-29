package chat

// An agent whose memory block has remember notes something at once when
// someone asks it to remember it, or corrects what it remembered, rather
// than when its batch is taken, hours later. Who asked is noted with it by
// the code, so the agent cannot note a fact with no one behind it; the
// entry is about them, and fades, merges, and is forgotten like any other.
// There is no tool to delete: anyone could have the agent forget what is
// noted about someone else.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	contract "github.com/TundraWork/Ex-Otogi/pkg/chat"
	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// rememberTool is the function an agent with memory.remember notes with. It
// does not end the reply.
const rememberTool = "remember"

// rememberMostRunes is the longest a note may be: an entry is a sentence,
// and a long one would be something pasted.
const rememberMostRunes = 300

// noter is remember in one reply: the messages it answers say who may have
// asked.
type noter struct {
	m    *Module
	p    *profile
	to   otogi.Destination
	msgs []otogi.Event
}

// asker is a sender of the messages a reply answers: as the reply's turn
// names them, and as an entry's text does, without the operator mark.
type asker struct {
	id, name, plain string
}

// askers are the senders of the messages n answers that the platform names,
// each once, in order.
func (n *noter) askers() []asker {
	var out []asker
	for _, e := range n.msgs {
		id := string(e.Actor.ID)
		if id == "" || slices.ContainsFunc(out, func(a asker) bool { return a.id == id }) {
			continue
		}
		out = append(out, asker{
			id:    id,
			name:  n.m.nameOf(e.Platform, id, speaker(e.Actor), string(e.Actor.Role)),
			plain: withoutOperatorMark(n.m.nameOf(e.Platform, id, speaker(e.Actor), "")),
		})
	}
	return out
}

func (n *noter) tool() llm.Tool {
	classes := make([]string, 0, len(memoryClasses))
	names := make([]string, 0, len(memoryClasses))
	for _, c := range memoryClasses {
		classes = append(classes, c.name+", "+strings.ReplaceAll(c.about, "{agent}", "you"))
		names = append(names, c.name)
	}
	enum, _ := json.Marshal(names)
	props := `"what":{"type":"string","description":"the thing itself, in a sentence naming whom it is about; not who asked you, when, or why"},` +
		`"class":{"type":"string","enum":` + string(enum) + `,"description":` + jsonString("What kind of thing it is: "+strings.Join(classes, "; ")+".") + `}`
	required := `"what","class"`
	// A reply to several people's messages says which of them asked: the
	// entry is about them, and names them.
	askers := n.askers()
	if who := askerNames(askers); len(who) > 1 {
		byName, _ := json.Marshal(who)
		props += `,"asked_by":{"type":"string","enum":` + string(byName) + `,"description":"which of them asked you to note it"}`
		required += `,"asked_by"`
	}
	return llm.NewTool(llm.Function{
		Name: rememberTool,
		Description: "Note something in your memory of this chat now: only when someone asks you to remember it, or corrects something you remembered about them. " +
			"What the chat says otherwise is taken into your memory later without this. Who asked and when are noted with it: write only the thing itself.",
		Parameters: json.RawMessage(`{"type":"object","properties":{` + props + `},"required":[` + required + `]}`),
	}, func(ctx context.Context, _ otogi.Event, args json.RawMessage) (any, error) {
		var in struct {
			What    string `json:"what"`
			Class   string `json:"class"`
			AskedBy string `json:"asked_by"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, fmt.Errorf(`want {"what": ..., "class": ...}: %w`, err)
		}
		what := strings.Join(strings.Fields(in.What), " ")
		switch {
		case what == "":
			return nil, errors.New("say what to note")
		case utf8.RuneCountInString(what) > rememberMostRunes:
			return nil, fmt.Errorf("too long: note it in a sentence, at most %d characters", rememberMostRunes)
		}
		class, ok := classNamed(in.Class)
		if !ok {
			return nil, fmt.Errorf("class %q: want one of %s", in.Class, strings.Join(names, ", "))
		}
		by, err := askedBy(askers, in.AskedBy)
		if err != nil {
			return nil, err
		}
		text, err := n.note(ctx, what, class, by)
		if err != nil {
			return nil, err
		}
		return map[string]string{"noted": text}, nil
	})
}

// askerNames are askers' names as the turn gives them, each once.
func askerNames(askers []asker) []string {
	var out []string
	for _, a := range askers {
		if !slices.Contains(out, a.name) {
			out = append(out, a.name)
		}
	}
	return out
}

// askedBy is who of askers asked, by name: all of them when they go by one
// name, else those named so. A name with the marks the turn gives is taken
// before one without: someone named like an operator does not ask as one.
func askedBy(askers []asker, name string) ([]asker, error) {
	names := askerNames(askers)
	switch len(names) {
	case 0:
		return nil, errors.New("nobody named asked: nothing noted")
	case 1:
		return askers, nil
	}
	name = strings.TrimSpace(name)
	by := slices.DeleteFunc(slices.Clone(askers), func(a asker) bool { return a.name != name })
	if len(by) == 0 {
		by = slices.DeleteFunc(slices.Clone(askers), func(a asker) bool { return a.plain != name })
	}
	if len(by) == 0 {
		return nil, fmt.Errorf("asked_by %q: want one of %s", name, strings.Join(names, ", "))
	}
	return by, nil
}

// note keeps what in the agent's memory, under class, as asked by by and
// about them, and returns the entry's text.
func (n *noter) note(ctx context.Context, what string, class memoryClass, by []asker) (string, error) {
	people := map[string]string{}
	var plain, ids []string
	for _, a := range by {
		people[a.id] = a.name
		plain = append(plain, a.plain)
		ids = append(ids, string(n.to.Platform)+":"+a.id)
	}
	slices.Sort(plain)
	slices.Sort(ids)
	text := strings.Join(plain, ", ") + " asked " + n.p.title() + " to note: " + what
	now := n.m.now()
	// Who asked, as a kept sticker's adder is named: platform:actor.
	e := memoryEntry{Text: text, People: people, Class: class.name, HalfLife: class.days, Reviewed: now, Created: now, Updated: now, Source: contract.FromRemember, AddedBy: strings.Join(ids, ", ")}
	if err := n.m.store.keepMemory(ctx, n.p.Name, n.to, []memoryChange{{entry: e}}, nil); err != nil {
		return "", err
	}
	return text, nil
}

// jsonString is s as a JSON string.
func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
