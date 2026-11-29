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

	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// rememberTool is the function an agent with memory.remember notes with. It
// does not end the reply.
const rememberTool = "remember"

// rememberMostRunes is the longest a note may be: an entry is a sentence,
// and a long one would be something pasted.
const rememberMostRunes = 300

// noter is remember in one reply: the messages it answers say who asked.
type noter struct {
	m    *Module
	p    *profile
	to   otogi.Destination
	msgs []otogi.Event
}

func (n *noter) tool() llm.Tool {
	classes := make([]string, 0, len(memoryClasses))
	names := make([]string, 0, len(memoryClasses))
	for _, c := range memoryClasses {
		classes = append(classes, c.name+", "+strings.ReplaceAll(c.about, "{agent}", "you"))
		names = append(names, c.name)
	}
	enum, _ := json.Marshal(names)
	return llm.NewTool(llm.Function{
		Name: rememberTool,
		Description: "Note something in your memory of this chat now: only when someone asks you to remember it, or corrects something you remembered about them. " +
			"What the chat says otherwise is taken into your memory later without this. Who asked and when are noted with it: write only the thing itself.",
		Parameters: json.RawMessage(`{"type":"object","properties":{` +
			`"what":{"type":"string","description":"the thing itself, in a sentence naming whom it is about; not who asked you, when, or why"},` +
			`"class":{"type":"string","enum":` + string(enum) + `,"description":` + jsonString("What kind of thing it is: "+strings.Join(classes, "; ")+".") + `}},` +
			`"required":["what","class"]}`),
	}, func(ctx context.Context, _ otogi.Event, args json.RawMessage) (any, error) {
		var in struct {
			What  string `json:"what"`
			Class string `json:"class"`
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
		text, err := n.note(ctx, what, class)
		if err != nil {
			return nil, err
		}
		return map[string]string{"noted": text}, nil
	})
}

// note keeps what in the agent's memory, under class, as asked by the
// senders of the messages it answers, and returns the entry's text.
func (n *noter) note(ctx context.Context, what string, class memoryClass) (string, error) {
	people := map[string]string{}
	var askers []string
	for _, e := range n.msgs {
		id := string(e.Actor.ID)
		if id == "" || people[id] != "" {
			continue
		}
		people[id] = n.m.nameOf(e.Platform, id, speaker(e.Actor), string(e.Actor.Role))
		askers = append(askers, withoutOperatorMark(n.m.nameOf(e.Platform, id, speaker(e.Actor), "")))
	}
	if len(askers) == 0 {
		return "", errors.New("nobody named asked: nothing noted")
	}
	slices.Sort(askers)
	text := strings.Join(askers, ", ") + " asked " + n.p.title() + " to note: " + what
	now := n.m.now()
	e := memoryEntry{Text: text, People: people, Class: class.name, HalfLife: class.days, Reviewed: now, Created: now, Updated: now}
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
