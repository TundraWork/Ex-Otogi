package chat

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"slices"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/TundraWork/Ex-Otogi/pkg/llm"
	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

//go:embed migrations/*.sql
var migrations embed.FS

// store is the module's private database: the transcript, threads, and the
// messages agents sent.
type store struct{ db *sql.DB }

func openStore(ctx context.Context, db *sql.DB) (*store, error) {
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return nil, fmt.Errorf("chat store: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, sub)
	if err != nil {
		return nil, fmt.Errorf("chat store: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return nil, fmt.Errorf("chat store: migrate: %w", err)
	}
	return &store{db: db}, nil
}

// line is one transcript message.
type line struct {
	SourceID  string
	At        time.Time
	ActorID   string
	ActorName string
	// ActorRole is the sender's standing in the conversation when they sent
	// it, as the platform gave it: owner, admin, or empty.
	ActorRole string
	Outgoing  bool
	Text      string
	Media     []otogi.Media
	ReplyTo   string
	// Sticker is what a sticker an agent sent shows; empty for other
	// messages. It is read from sent, not kept in the transcript.
	Sticker string
	// Addressees is whom the judgment found the message talks to, surest
	// first; nil for messages it did not judge, or whose judgment failed.
	Addressees []addressee
}

// addressee is one answer of the judgment about whom a message talks to.
type addressee struct {
	Name string  `json:"name"`
	P    float64 `json:"p"`
	// Wake is, for an agent, the threshold its wake was judged against
	// (judge.wake times the sender's factor); zero for a person.
	Wake float64 `json:"wake,omitempty"`
}

// record keeps a created or edited message.
func (s *store) record(ctx context.Context, to otogi.Destination, l line) error {
	media, err := json.Marshal(l.Media)
	if err != nil {
		return fmt.Errorf("chat store: encode media: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO transcript (platform, account, conversation, source_id, at, actor_id, actor_name, actor_role, outgoing, text, media, reply_to)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (platform, account, conversation, source_id) DO UPDATE SET text = excluded.text, media = excluded.media`,
		to.Platform, to.Account, to.Conversation, l.SourceID, l.At.UnixMilli(), l.ActorID, l.ActorName, l.ActorRole, l.Outgoing, l.Text, string(media), l.ReplyTo)
	if err != nil {
		return fmt.Errorf("chat store: record message: %w", err)
	}
	return nil
}

// address keeps whom the judgment found a message talks to.
func (s *store) address(ctx context.Context, to otogi.Destination, sourceID string, as []addressee) error {
	b, err := json.Marshal(as)
	if err != nil {
		return fmt.Errorf("chat store: encode addressees: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE transcript SET addressees = ? WHERE platform = ? AND account = ? AND conversation = ? AND source_id = ?",
		string(b), to.Platform, to.Account, to.Conversation, sourceID); err != nil {
		return fmt.Errorf("chat store: keep addressees: %w", err)
	}
	return nil
}

// spoke reports whether the transcript keeps a message the actor sent in
// the conversation.
func (s *store) spoke(ctx context.Context, to otogi.Destination, actor string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, "SELECT 1 FROM transcript WHERE platform = ? AND account = ? AND conversation = ? AND actor_id = ? AND outgoing = 0 AND deleted = 0 LIMIT 1",
		to.Platform, to.Account, to.Conversation, actor).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("chat store: find sender: %w", err)
	}
	return true, nil
}

// forget marks a deleted message.
func (s *store) forget(ctx context.Context, platform otogi.PlatformID, account otogi.AccountID, sourceID string) error {
	if _, err := s.db.ExecContext(ctx, "UPDATE transcript SET deleted = 1 WHERE platform = ? AND account = ? AND source_id = ?", platform, account, sourceID); err != nil {
		return fmt.Errorf("chat store: forget message: %w", err)
	}
	return nil
}

// lineColumns selects a transcript message, t, with what a sticker an agent
// sent shows, and the media of a picture it sent again, from sent s.
const lineColumns = `SELECT t.source_id, t.at, t.actor_id, t.actor_name, t.actor_role, t.outgoing, t.text, t.media, t.reply_to, t.addressees, coalesce(s.sticker, ''), coalesce(s.media, '')
	FROM transcript t LEFT JOIN sent s
	ON s.platform = t.platform AND s.account = t.account AND s.conversation = t.conversation AND s.source_id = t.source_id`

// message returns a transcript message, if it is kept and not deleted.
func (s *store) message(ctx context.Context, to otogi.Destination, sourceID string) (line, bool, error) {
	lines, err := s.lines(ctx, lineColumns+" WHERE t.platform = ? AND t.account = ? AND t.conversation = ? AND t.source_id = ? AND t.deleted = 0",
		to.Platform, to.Account, to.Conversation, sourceID)
	if err != nil || len(lines) == 0 {
		return line{}, false, err
	}
	return lines[0], true, nil
}

// recent returns up to n messages of the conversation before the given
// time, oldest first; of those sent the same millisecond, by source ID, as
// read_chat reads on from them (linesBack).
func (s *store) recent(ctx context.Context, to otogi.Destination, before time.Time, n int) ([]line, error) {
	lines, err := s.lines(ctx, lineColumns+`
		WHERE t.platform = ? AND t.account = ? AND t.conversation = ? AND t.at < ? AND t.deleted = 0 ORDER BY t.at DESC, t.source_id DESC LIMIT ?`,
		to.Platform, to.Account, to.Conversation, before.UnixMilli(), n)
	slices.Reverse(lines)
	return lines, err
}

// linesBack returns up to n messages of the chat before l, by time and then
// source ID, sent from from to until, newest first, deleted ones left out;
// a zero from or until leaves that end open.
func (s *store) linesBack(ctx context.Context, to otogi.Destination, l line, from, until time.Time, n int) ([]line, error) {
	// The range on at, bounded above by l, is where the index starts: read
	// back batch by batch, each starts where the last ended.
	lo, hi := int64(math.MinInt64), l.At.UnixMilli()
	if !from.IsZero() {
		lo = from.UnixMilli()
	}
	if !until.IsZero() {
		hi = min(hi, until.UnixMilli())
	}
	return s.lines(ctx, lineColumns+`
		WHERE t.platform = ? AND t.account = ? AND t.conversation = ? AND t.deleted = 0 AND (t.at < ? OR t.at = ? AND t.source_id < ?) AND t.at BETWEEN ? AND ?
		ORDER BY t.at DESC, t.source_id DESC LIMIT ?`,
		to.Platform, to.Account, to.Conversation, l.At.UnixMilli(), l.At.UnixMilli(), l.SourceID, lo, hi, n)
}

func (s *store) lines(ctx context.Context, query string, args ...any) ([]line, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("chat store: read transcript: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []line
	for rows.Next() {
		var l line
		var at int64
		var media, addressees, resent string
		if err := rows.Scan(&l.SourceID, &at, &l.ActorID, &l.ActorName, &l.ActorRole, &l.Outgoing, &l.Text, &media, &l.ReplyTo, &addressees, &l.Sticker, &resent); err != nil {
			return nil, fmt.Errorf("chat store: read transcript: %w", err)
		}
		l.At = time.UnixMilli(at)
		if err := json.Unmarshal([]byte(media), &l.Media); err != nil {
			return nil, fmt.Errorf("chat store: decode media: %w", err)
		}
		if addressees != "" {
			if err := json.Unmarshal([]byte(addressees), &l.Addressees); err != nil {
				return nil, fmt.Errorf("chat store: decode addressees: %w", err)
			}
		}
		// A picture sent again reads as its original message has it, which
		// sent keeps: the platform may give it back with no attachment.
		if resent != "" {
			var md otogi.Media
			if err := json.Unmarshal([]byte(resent), &md); err != nil {
				return nil, fmt.Errorf("chat store: decode media sent again: %w", err)
			}
			l.Media = []otogi.Media{md}
		}
		// An agent's sticker or picture sent again is that picture alone:
		// the text the platform gives back with it is a stand-in, as QQ's
		// [image].
		if l.Sticker != "" || resent != "" {
			l.Text = ""
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("chat store: read transcript: %w", err)
	}
	return out, nil
}

// agentTurn finds the turn an agent message answers from, its profile, and
// what made the agent answer (empty for turns from before it was kept).
func (s *store) agentTurn(ctx context.Context, ref otogi.EventRef) (id int64, profile, cause string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT t.id, t.profile, t.cause FROM sent s JOIN turns t ON t.id = s.turn
		WHERE s.platform = ? AND s.account = ? AND s.conversation = ? AND s.source_id = ?`,
		ref.Platform, ref.Account, ref.Conversation, ref.SourceEvent).Scan(&id, &profile, &cause)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", "", false, nil
	}
	if err != nil {
		return 0, "", "", false, fmt.Errorf("chat store: find agent message: %w", err)
	}
	return id, profile, cause, true, nil
}

// storedTurn is a thread turn with what the transcript knows it by.
type storedTurn struct {
	ID       int64
	Turn     llm.Turn
	SourceID string   // the user message, for user turns
	Sent     []string // the agent messages answering from it
}

// path returns the thread from its start to turn id, oldest first. A thread
// whose start was pruned begins at its oldest kept turn.
func (s *store) path(ctx context.Context, id int64) ([]storedTurn, error) {
	var out []storedTurn
	for id != 0 {
		var raw string
		var parent sql.NullInt64
		t := storedTurn{ID: id}
		err := s.db.QueryRowContext(ctx, "SELECT parent, turn, source_id FROM turns WHERE id = ?", id).Scan(&parent, &raw, &t.SourceID)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("chat store: read turn %d: %w", id, err)
		}
		if err := json.Unmarshal([]byte(raw), &t.Turn); err != nil {
			return nil, fmt.Errorf("chat store: decode turn %d: %w", id, err)
		}
		rows, err := s.db.QueryContext(ctx, "SELECT source_id FROM sent WHERE turn = ?", id)
		if err != nil {
			return nil, fmt.Errorf("chat store: read sent: %w", err)
		}
		for rows.Next() {
			var source string
			if err := rows.Scan(&source); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("chat store: read sent: %w", err)
			}
			t.Sent = append(t.Sent, source)
		}
		_ = rows.Close()
		out = append(out, t)
		id = parent.Int64
	}
	slices.Reverse(out)
	return out, nil
}

// sentMessage is a message an agent sent, and what it shows when it is a
// sticker, or the original's media when it is a picture sent again.
type sentMessage struct {
	Ref     otogi.EventRef
	Sticker string
	Media   *otogi.Media
}

// thread adds turns after parent (0 starts a thread) and maps the agent's
// sent messages to the last one, in one transaction. cause is what made the
// agent answer. It returns the new turns' IDs.
func (s *store) thread(ctx context.Context, profile, cause string, to otogi.Destination, parent int64, turns []storedTurn, sent []sentMessage, now time.Time) ([]int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("chat store: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var ids []int64
	for _, t := range turns {
		raw, err := json.Marshal(t.Turn)
		if err != nil {
			return nil, fmt.Errorf("chat store: encode turn: %w", err)
		}
		var p any
		if parent != 0 {
			p = parent
		}
		res, err := tx.ExecContext(ctx, "INSERT INTO turns (profile, platform, account, conversation, parent, turn, source_id, created_at, cause) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
			profile, to.Platform, to.Account, to.Conversation, p, string(raw), t.SourceID, now.UnixMilli(), cause)
		if err != nil {
			return nil, fmt.Errorf("chat store: add turn: %w", err)
		}
		if parent, err = res.LastInsertId(); err != nil {
			return nil, fmt.Errorf("chat store: add turn: %w", err)
		}
		ids = append(ids, parent)
	}
	for _, m := range sent {
		ref := m.Ref
		if ref.SourceEvent == "" {
			continue // a send the platform confirmed without naming the message
		}
		var media []byte
		if m.Media != nil {
			if media, err = json.Marshal(m.Media); err != nil {
				return nil, fmt.Errorf("chat store: encode media sent again: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO sent (platform, account, conversation, source_id, turn, sticker, media) VALUES (?, ?, ?, ?, ?, ?, ?)",
			ref.Platform, ref.Account, ref.Conversation, ref.SourceEvent, parent, m.Sticker, string(media)); err != nil {
			return nil, fmt.Errorf("chat store: map sent message: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("chat store: %w", err)
	}
	return ids, nil
}

// prune deletes what is older than cutoff.
func (s *store) prune(ctx context.Context, cutoff time.Time) (int64, error) {
	var total int64
	for _, q := range []string{
		"DELETE FROM transcript WHERE at < ?",
		"DELETE FROM sent WHERE turn IN (SELECT id FROM turns WHERE created_at < ?)",
		"DELETE FROM turns WHERE created_at < ?",
	} {
		res, err := s.db.ExecContext(ctx, q, cutoff.UnixMilli())
		if err != nil {
			return total, fmt.Errorf("chat store: prune: %w", err)
		}
		n, _ := res.RowsAffected()
		total += n
	}
	return total, nil
}
