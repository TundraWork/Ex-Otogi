-- +goose Up
-- Whom a judged group message talks to, as the judgment answered it: a JSON
-- array of {"name", "p"}, surest first, an agent's with the wake threshold
-- it was judged against ("wake"). Empty for messages not judged. It goes
-- with its message when retention prunes the transcript.
ALTER TABLE transcript ADD COLUMN addressees TEXT NOT NULL DEFAULT '';
