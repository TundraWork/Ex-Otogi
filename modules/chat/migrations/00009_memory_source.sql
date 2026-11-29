-- +goose Up
-- How each entry of a memory was first written: by a batch, by the agent's
-- remember tool, or by the operator in the control panel (chat.FromBatch,
-- FromRemember, FromPanel), and who added it, for the operator's, or asked
-- the agent to remember it, as platform:actor. The operator's entries are
-- never forgotten, and no batch changes them.
-- Entries noted before this are taken as a batch's: none was released.
ALTER TABLE memories ADD COLUMN source TEXT NOT NULL DEFAULT 'batch';
ALTER TABLE memories ADD COLUMN added_by TEXT NOT NULL DEFAULT '';
