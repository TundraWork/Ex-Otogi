package qq

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/TundraWork/Ex-Otogi/pkg/otogi"
)

// A stream is Markdown to QQ, so a reply with no formatting streams
// escaped too, its last chunk as well; the transcript gets what was written.
func TestStreamEscapesPlainText(t *testing.T) {
	x, srv, s := newEffects(t)
	ctx := context.Background()
	now := clocked(x)
	_ = s.PutOrigin(ctx, "e1", "m1", "user:U1", *now)
	st := openStream(t, x, "k", "e1", "user:U1")
	if shown, err := st.Update(ctx, otogi.TextMessage("a*b")); !shown || err != nil {
		t.Fatalf("update: %v, %v", shown, err)
	}
	if _, err := st.Close(ctx, otogi.TextMessage("a*b _c_")); err != nil {
		t.Fatal(err)
	}
	if got := srv.chunk(0)["content_raw"]; got != `a\*b` {
		t.Errorf("first chunk %q", got)
	}
	if got := srv.chunk(srv.chunks() - 1)["content_raw"]; got != `a\*b \_c\_` {
		t.Errorf("last chunk %q", got)
	}
	if events := queued(t, s); len(events) != 1 || events[0].Message.PlainText() != "a*b _c_" {
		t.Fatalf("events = %+v", events)
	}
}

// A stream closed with nothing new finishes with what it showed, escaped
// once; when the stream broke, what it showed goes as an ordinary message,
// as written.
func TestStreamClosedEmpty(t *testing.T) {
	for _, broken := range []bool{false, true} {
		x, srv, s := newEffects(t)
		ctx := context.Background()
		now := clocked(x)
		_ = s.PutOrigin(ctx, "e1", "m1", "user:U1", *now)
		if broken {
			srv.fail = func(path string, body map[string]any) (int, string, bool) {
				if strings.HasSuffix(path, "/stream_messages") && body["index"] == 1.0 {
					return 400, `{"code":40007,"message":"content prefix changed"}`, true
				}
				return 0, "", false
			}
		}
		st := openStream(t, x, "k", "e1", "user:U1")
		_, _ = st.Update(ctx, otogi.TextMessage("a*b"))
		*now = now.Add(time.Second)
		_, _ = st.Update(ctx, otogi.TextMessage("a*b c"))
		if _, err := st.Close(ctx, otogi.Message{}); err != nil {
			t.Fatal(err)
		}
		if broken {
			if srv.count() != 1 || srv.post(0)["msg_type"] != 0.0 || srv.post(0)["content"] != "a*b" {
				t.Fatalf("broken: %d messages, %v", srv.count(), srv.post(0))
			}
			continue
		}
		if got := srv.chunk(srv.chunks() - 1); got["input_state"] != 10.0 || got["content_raw"] != "a\\*b c" || srv.count() != 0 {
			t.Fatalf("last chunk %v, %d messages", got, srv.count())
		}
		if events := queued(t, s); len(events) != 1 || events[0].Message.PlainText() != "a*b c" {
			t.Fatalf("events = %+v", events)
		}
	}
}
