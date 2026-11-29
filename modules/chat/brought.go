package chat

// An agent whose memory block has recall is brought, before each reply, the
// memories that bear on it: the request before the reply (batch.go's brief)
// asks the decision service of each candidate whether it does, and up to
// memoryBringMost past the threshold end the agent's turn, in that request
// alone. Those it is brought are not reviewed: about four in ten brought on
// Eku's chats did not bear on the round, and reviewing them would keep the
// wrong ones longer. What the agent wants beyond them it recalls.

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/TundraWork/Ex-Otogi/pkg/decision"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

const (
	// memoryCandidatesMost is the most memories one request before a reply
	// asks about: some 81 input tokens each, so 60 add about 5,000. Eku's
	// main group has some 30 to 40 about the people present.
	memoryCandidatesMost = 60
	// memoryBringMost is the most memories brought to one reply: of the 42
	// rounds on Eku's chats that brought any, 26 brought 1, 11 brought 2,
	// and 5 brought 3 or more.
	memoryBringMost = 3
)

// broughtHeader opens the note of the memories brought to a reply.
const broughtHeader = "From your memory of this chat, what may bear on this, each with the date it was noted. It may be out of date: where someone now says otherwise, go by what they say."

// memoryBrief is what the request before a reply said of an agent's
// memories: how many it asked about, those brought with their scores, or
// the error that left it unknown.
type memoryBrief struct {
	Candidates int            `json:"candidates"`
	Threshold  float64        `json:"threshold"`
	Brought    []broughtEntry `json:"brought,omitempty"`
	Error      string         `json:"error,omitempty"`
	entries    []memoryEntry  // those brought, surest first
}

type broughtEntry struct {
	ID    int64   `json:"id"`
	Score float64 `json:"score"`
}

// recalls reports whether p is brought the memories that bear on a reply.
func (p *profile) recalls() bool { return p.memory != nil && p.memory.recall > 0 }

// memoryQuestionID is the question about entry id, and its key in the
// request's memories.
func memoryQuestionID(id int64) string { return "m" + strconv.FormatInt(id, 10) }

// memoryQuestion asks whether the memory under id bears on the reply. Asked
// with criteria, or as "would the agent use it", it caught no more on Eku's
// chats and cost more.
func memoryQuestion(id string) decision.Question {
	return decision.Question{Instructions: "The agent remembers " + id + " in state.memories. In answering the batch, does it bear on what is being talked about or on the people present?"}
}

// memoryCandidates is what p's memory of the chat of es is asked about
// before it answers them: the entries about the people who sent es or a
// message of the recent chat it sees, and those about no one, the chat's
// own; with more than memoryCandidatesMost, the operator's first, then
// those reviewed last. remembers
// is whether p remembers anything of the chat at all.
func (m *Module) memoryCandidates(ctx context.Context, p *profile, es []otogi.Event) (candidates []memoryEntry, remembers bool, err error) {
	to := es[0].Destination()
	book, err := m.store.book(ctx, p.Name, to)
	if err != nil || len(book) == 0 {
		return nil, false, err
	}
	present := map[string]bool{}
	for _, e := range es {
		present[string(e.Actor.ID)] = true
	}
	if p.context > 0 {
		recent, err := m.store.newest(ctx, to, p.context)
		if err != nil {
			return nil, false, err
		}
		for _, l := range recent {
			if !l.Outgoing {
				present[l.ActorID] = true
			}
		}
	}
	delete(present, "")
	var out []memoryEntry
	for _, e := range book {
		about := len(e.People) == 0
		for id := range e.People {
			about = about || present[id]
		}
		if about {
			out = append(out, e)
		}
	}
	if len(out) > memoryCandidatesMost {
		// The operator's are few, added one by one, and meant to be used.
		slices.SortStableFunc(out, func(a, b memoryEntry) int {
			if a.kept() != b.kept() {
				if a.kept() {
					return -1
				}
				return 1
			}
			return b.Reviewed.Compare(a.Reviewed)
		})
		out = out[:memoryCandidatesMost]
		slices.SortFunc(out, func(a, b memoryEntry) int { return cmp.Compare(a.ID, b.ID) })
	}
	return out, true, nil
}

// bring keeps of candidates those answers judge to bear on the reply, past
// the threshold, surest first, at most memoryBringMost.
func (b *memoryBrief) bring(candidates []memoryEntry, answers map[string]float64) {
	type scored struct {
		e     memoryEntry
		score float64
	}
	var past []scored
	for _, e := range candidates {
		if s, ok := answers[memoryQuestionID(e.ID)]; ok && s >= b.Threshold {
			past = append(past, scored{e, s})
		}
	}
	slices.SortStableFunc(past, func(x, y scored) int { return cmp.Compare(y.score, x.score) })
	for _, s := range past[:min(len(past), memoryBringMost)] {
		b.entries = append(b.entries, s.e)
		b.Brought = append(b.Brought, broughtEntry{ID: s.e.ID, Score: s.score})
	}
}

// broughtNote is the note of the memories brought to a reply in to; "" when
// none are.
func (m *Module) broughtNote(ctx context.Context, to otogi.Destination, b *memoryBrief) (string, error) {
	if b == nil || len(b.entries) == 0 {
		return "", nil
	}
	text, err := m.remembered(ctx, to, broughtHeader, b.entries)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("(%s)", text), nil
}
