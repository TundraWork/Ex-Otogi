package chat

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// An agent's share of a group chat: how much it has followed up and spoken
// up unasked, against how much a typical member of the chat has spoken
// (EXO-2, section 5; EXO-19). Past its allowance its follow and chime
// thresholds rise.
//
// How far back the share looks is measured on the chat's own clock, which
// moves one step per member message, as a chat does not talk at an even
// pace; silence past the chat's normal pause moves it on too, one step per
// pace.silence, so that a chat picked up hours later has mostly forgotten
// the last. The normal pause is how long the chat's longer pauses run: the
// 95th percentile of its last pauseGaps gaps, read as log-normal with
// Huber's estimates of location and scale, so that the seconds between
// messages sent in a row do not make every pause look long. Each message
// counts 2^(-steps/pace.memory), steps being how far the clock has moved on
// since: those who stopped talking fade out, within minutes in a busy chat,
// over hours in a slow one.
//
// From the members' faded counts a_i:
//   - the effective number of people k = (Σa)²/Σa², the inverse Simpson
//     index (Laakso and Taagepera's effective number of parties): one who
//     said a word or two barely counts;
//   - the typical member's count, a Huber M-estimate weighting each member
//     by how present they are, min(1, a/presentAt): steadier than a median,
//     which jumps between a few small counts, and not dragged by one member
//     flooding the chat as a mean is.
//
// The share is the agent's faded unasked messages over the typical member's
// count, each message counted as a member's is: a reply sent as several
// messages, or with a sticker after it, takes more of the share than one
// sent as one. The agent may reach crowd - (crowd-alone)·e^(-(k-1)/growth) before
// its thresholds rise, pace.step for each typical member's count it is
// past, up to shareCap: less than the one person talking, a little more in a
// crowd, never past crowd. The defaults are those Eku ran from 2026-12-02 to
// 12-05: holding back 40 of her follow-ups and 18 of her chimes, mostly in
// busy stretches where she still spoke every minute or two, she spoke up
// unasked 8.5 times per 100 member messages, against 6.2 under the share
// before. At alone 0.8, crowd 3, and step 0.1, a replay of 18.5 hours of
// her chats held back nothing.
const (
	// shareMemories is how many times pace.memory of the chat's last
	// messages are read: each member message moves the clock on at least a
	// step, so those further back count less than 2^-8, 1/256.
	shareMemories = 8
	// pauseGaps is how many of the last gaps between member messages the
	// normal pause is read from; under pauseGapsMin, it is pauseFallback.
	pauseGaps     = 20
	pauseGapsMin  = 10
	pauseFallback = 10 * time.Minute
	// pauseZ is the normal deviate of the percentile the normal pause is:
	// the 95th.
	pauseZ = 1.6449
	// pauseScaleMin is the least scale of log gaps, so that a chat whose
	// gaps are all alike still pauses past them.
	pauseScaleMin = 0.3
	// huberC is Huber's tuning constant: 95% efficient for normal data.
	huberC = 1.345
	// madScale makes the median absolute deviation a normal's standard
	// deviation.
	madScale = 1.4826
	// presentAt is the faded count at which a member counts as fully
	// present for the typical member's count.
	presentAt = 2.0
	// typicalScaleMin is the least scale of the members' counts: half a
	// message.
	typicalScaleMin = 0.5
	// shareCap is as high as the share raises a threshold: a judgment this
	// sure passes however much the agent has said. Of Eku's live chimes,
	// 0.3% are this sure that she has something to add, and 1% of her
	// follow-ups that they carry on with her.
	shareCap = 0.9
)

// pace is a profile's judge.pace, validated.
type pace struct {
	memory               float64
	silence, pauseMax    time.Duration
	alone, crowd, growth float64
	step                 float64
}

// paceOf validates c, nil taking every default.
func paceOf(c *PaceConfig) (pace, error) {
	if c == nil {
		c = &PaceConfig{}
	}
	p := pace{
		memory:   cmp.Or(c.Memory, defaultPaceMemory),
		silence:  cmp.Or(time.Duration(c.Silence), defaultPaceSilence),
		pauseMax: cmp.Or(time.Duration(c.PauseMax), defaultPacePauseMax),
		alone:    cmp.Or(c.Alone, defaultPaceAlone),
		crowd:    cmp.Or(c.Crowd, defaultPaceCrowd),
		growth:   cmp.Or(c.Growth, defaultPaceGrowth),
		step:     cmp.Or(c.Step, defaultPaceStep),
	}
	switch {
	case p.memory < 1:
		return pace{}, errors.New("memory must be at least 1")
	case p.silence <= 0:
		return pace{}, errors.New("silence must be positive")
	case p.pauseMax < 0:
		return pace{}, errors.New("pause_max must not be negative")
	case p.alone < 0:
		return pace{}, errors.New("alone must not be negative")
	case p.crowd < p.alone:
		return pace{}, fmt.Errorf("crowd (%g) is less than alone (%g)", p.crowd, p.alone)
	case p.growth <= 0:
		return pace{}, errors.New("growth must be positive")
	case p.step < 0:
		return pace{}, errors.New("step must not be negative")
	}
	return p, nil
}

// lines is how many of the chat's last messages the share reads: 400 at the
// default memory.
func (p pace) lines() int { return int(math.Ceil(shareMemories * p.memory)) }

// allowed is the share the agent may reach with people talking.
func (p pace) allowed(people float64) float64 {
	return p.crowd - (p.crowd-p.alone)*math.Exp(-(max(1, people)-1)/p.growth)
}

// shareOf is an agent's share of a chat, as a judgment records it.
type shareOf struct {
	Ratio    float64 `json:"ratio"`    // its messages over the typical member's
	Allowed  float64 `json:"allowed"`  // the ratio past which its thresholds rise
	Messages float64 `json:"messages"` // its unasked messages, faded
	Typical  float64 `json:"typical"`  // the typical member's messages, faded
	People   float64 `json:"people"`   // the effective number of people talking
}

// threshold is base raised by s: step per time past the allowance, up to
// shareCap. A base above the cap stays as it is.
func (s shareOf) threshold(base, step float64) float64 {
	if base >= shareCap {
		return base
	}
	return min(shareCap, base+step*max(0, s.Ratio-s.Allowed))
}

// share is p's share of e's chat up to e. Replies it was called for do not
// count: a chat talking to the agent is no reason to hold it back.
func (m *Module) share(ctx context.Context, e otogi.Event, p *profile) (shareOf, error) {
	to := e.Destination()
	at := cmp.Or(e.OccurredAt, m.now())
	lines, err := m.store.recent(ctx, to, at.Add(time.Millisecond), p.pace.lines())
	if err != nil {
		return shareOf{}, err
	}
	steps := clock(lines, at, p.pace)
	now := steps[len(steps)-1]
	members := map[string]float64{}
	var sent float64
	for i, l := range lines {
		w := math.Exp2(-(now - steps[i]) / p.pace.memory)
		if !l.Outgoing {
			members[l.ActorID] += w
			continue
		}
		_, name, cause, found, err := m.store.agentTurn(ctx, otogi.EventRef{Platform: to.Platform, Account: to.Account, Conversation: to.Conversation, SourceEvent: otogi.SourceEventID(l.SourceID)})
		if err != nil {
			return shareOf{}, err
		}
		if found && name == p.Name && unasked(cause) {
			sent += w
		}
	}
	return shareOver(sent, members, p.pace), nil
}

// clock is the chat's clock at each of lines, oldest first, and last at at:
// one step per member message, and one per pace.silence of silence past
// the chat's normal pause before it. The agent's own lines move it on by
// neither.
func clock(lines []line, at time.Time, p pace) []float64 {
	steps := make([]float64, len(lines)+1)
	var gaps []time.Duration
	var last time.Time
	var c float64
	for i, l := range lines {
		if !l.Outgoing {
			if !last.IsZero() {
				gap := l.At.Sub(last)
				c += 1 + silent(gap, normalPause(gaps, p.pauseMax), p.silence)
				gaps = append(gaps, gap)
				if len(gaps) > pauseGaps {
					gaps = gaps[1:]
				}
			}
			last = l.At
		}
		steps[i] = c
	}
	if !last.IsZero() && at.After(last) {
		c += silent(at.Sub(last), normalPause(gaps, p.pauseMax), p.silence)
	}
	steps[len(lines)] = c
	return steps
}

// silent is the steps a gap moves the clock on past the normal pause.
func silent(gap, normal, silence time.Duration) float64 {
	return float64(max(0, gap-normal)) / float64(silence)
}

// normalPause is how long the chat's longer pauses run, from its last gaps:
// their 95th percentile on a log scale, at most pauseMax.
func normalPause(gaps []time.Duration, pauseMax time.Duration) time.Duration {
	if len(gaps) < pauseGapsMin {
		return min(pauseFallback, pauseMax)
	}
	logs := make([]float64, len(gaps))
	ones := make([]float64, len(gaps))
	for i, g := range gaps {
		logs[i], ones[i] = math.Log(max(g.Seconds(), 0.5)), 1
	}
	mu, scale := huber(logs, ones, pauseScaleMin)
	return min(pauseMax, time.Duration(math.Exp(mu+pauseZ*scale)*float64(time.Second)))
}

// shareOver is the share of the agent's sent messages against members'
// faded counts.
func shareOver(sent float64, members map[string]float64, p pace) shareOf {
	var xs, ws []float64
	var sum, squares float64
	for _, a := range members {
		if a <= 1e-9 {
			continue
		}
		xs, ws = append(xs, a), append(ws, min(1, a/presentAt))
		sum, squares = sum+a, squares+a*a
	}
	s := shareOf{Messages: sent, Typical: 1, People: 1}
	if squares > 0 {
		s.People = max(1, sum*sum/squares)
		typical, _ := huber(xs, ws, typicalScaleMin)
		s.Typical = max(1, typical)
	}
	s.Ratio = sent / s.Typical
	s.Allowed = p.allowed(s.People)
	return s
}

// huber is the Huber M-estimate of the location of xs, weighted by ws, with
// the scale the weighted median absolute deviation (at least scaleMin),
// held fixed; and that scale.
func huber(xs, ws []float64, scaleMin float64) (mu, scale float64) {
	mu = weightedMedian(xs, ws)
	dev := make([]float64, len(xs))
	for i, x := range xs {
		dev[i] = math.Abs(x - mu)
	}
	scale = max(scaleMin, madScale*weightedMedian(dev, ws))
	for range 100 {
		var num, den float64
		for i, x := range xs {
			w := ws[i]
			if z := math.Abs(x-mu) / scale; z > huberC {
				w *= huberC / z
			}
			num, den = num+w*x, den+w
		}
		next := num / den
		if math.Abs(next-mu) < 1e-9 {
			return next, scale
		}
		mu = next
	}
	return mu, scale
}

// weightedMedian is the lower weighted median of xs.
func weightedMedian(xs, ws []float64) float64 {
	order := make([]int, len(xs))
	var total float64
	for i := range order {
		order[i] = i
		total += ws[i]
	}
	slices.SortFunc(order, func(a, b int) int { return cmp.Compare(xs[a], xs[b]) })
	var acc float64
	for _, i := range order {
		if acc += ws[i]; acc >= total/2 {
			return xs[i]
		}
	}
	return xs[order[len(order)-1]]
}
