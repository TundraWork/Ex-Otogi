import assert from "node:assert/strict";
import { test } from "node:test";
// Node runs this file as it is, so the import names the file.
import {
  aboutChat,
  aboutInEffect,
  abouts,
  anyone,
  classLabel,
  forgets,
  type Memory,
  named,
  shown,
  sourceLabel,
  textProblem,
} from "./memory.ts";

const day = 86_400_000;
const now = Date.parse("2026-11-30T00:00:00Z");

function memory(id: number, over: Partial<Memory> = {}): Memory {
  return {
    id,
    text: `entry ${id}`,
    people: [],
    source: "batch",
    noted_at: new Date(now - id * day).toISOString(),
    updated_at: new Date(now - id * day).toISOString(),
    forgets_at: new Date(now + id * day).toISOString(),
    ...over,
  } as Memory;
}

const alice = { actor: "user:A", noted: "Alice", name: "Alicia" };
const bob = { actor: "user:B", noted: "Bob", name: "Bob" };

test("people are named as they go by now, with the name noted when it differs", () => {
  assert.deepEqual(named(memory(1, { people: [alice, bob] })), [
    { actor: "user:A", name: "Alicia", noted: "Alice" },
    { actor: "user:B", name: "Bob" },
  ]);
});

test("the filter by person offers those most written about first, then the chat itself", () => {
  const carol = { actor: "user:C", noted: "Carol", name: "Carol" };
  const entries = [
    memory(1, { people: [alice] }),
    memory(2, { people: [alice, bob] }),
    memory(3),
    memory(4, { people: [bob] }),
    memory(5, { people: [carol] }),
  ];
  assert.deepEqual(abouts(entries), [
    { value: "user:A", label: "Alicia", count: 2 },
    { value: "user:B", label: "Bob", count: 2 },
    { value: "user:C", label: "Carol", count: 1 },
    { value: aboutChat, label: "The chat itself", count: 1 },
  ]);
  assert.deepEqual(abouts([memory(1, { people: [bob] })]), [{ value: "user:B", label: "Bob", count: 1 }]);
});

test("entries are filtered by text, names now and as noted, and who they are about", () => {
  const entries = [
    memory(1, { text: "Drinks tea", people: [alice] }),
    memory(2, { text: "The chat says ds" }),
    memory(3, { text: "Has a cat", people: [bob] }),
  ];
  const ids = (text: string, about: string) => shown(entries, { text, about, sort: "newest" }).map((m) => m.id);
  assert.deepEqual(ids("", anyone), [1, 2, 3]);
  assert.deepEqual(ids("TEA", anyone), [1]);
  assert.deepEqual(ids("alicia", anyone), [1]);
  assert.deepEqual(ids("alice", anyone), [1], "the name noted finds it too");
  assert.deepEqual(ids("", aboutChat), [2]);
  assert.deepEqual(ids("", "user:B"), [3]);
  assert.deepEqual(ids("tea", "user:B"), []);
});

test("newest puts those noted last first; fading, those forgotten soonest, the operator's last", () => {
  const entries = [memory(3), memory(1), memory(2, { source: "panel", forgets_at: undefined }), memory(5)];
  assert.deepEqual(
    shown(entries, { text: "", about: anyone, sort: "newest" }).map((m) => m.id),
    [1, 2, 3, 5],
  );
  assert.deepEqual(
    shown(entries, { text: "", about: anyone, sort: "fading" }).map((m) => m.id),
    [1, 3, 5, 2],
  );
});

test("when an entry will be forgotten reads in days, weeks, or months", () => {
  const at = (days: number) => memory(1, { forgets_at: new Date(now + days * day).toISOString() });
  assert.equal(forgets(at(0.4), now), "within a day");
  assert.equal(forgets(at(1.2), now), "in about 1 day");
  assert.equal(forgets(at(9), now), "in about 9 days");
  assert.equal(forgets(at(20), now), "in about 3 weeks");
  assert.equal(forgets(at(200), now), "in about 7 months");
  assert.equal(forgets(memory(1, { source: "panel", forgets_at: undefined }), now), undefined);
});

test("an entry's source names who added it, or who asked, by the chat's names", () => {
  const names = { "user:A": "Alicia" };
  assert.equal(sourceLabel(memory(1), names), "Noted from the chat");
  assert.equal(sourceLabel(memory(1, { source: "remember" }), names), "Asked in the chat");
  assert.equal(
    sourceLabel(memory(1, { source: "remember", added_by: "qq:user:A, qq:user:Z" }), names),
    "Asked by Alicia, user:Z",
  );
  assert.equal(
    sourceLabel(
      memory(1, {
        source: "remember",
        added_by: "qq:user:A, qq:user:Z",
        people: [{ actor: "user:Z", name: "Zed", noted: "Zed" }],
      }),
      names,
    ),
    "Asked by Alicia, Zed",
    "one not seen lately is named as the entry noted them",
  );
  assert.equal(sourceLabel(memory(1, { source: "panel", added_by: "mihari" }), names), "Added by mihari");
});

test("an entry's text is one line of at most 300 characters", () => {
  assert.equal(textProblem("  \n "), "Write what to remember.");
  assert.equal(textProblem("あ".repeat(300)), "");
  assert.equal(textProblem("あ".repeat(301)), "301 characters; at most 300.");
  assert.equal(textProblem(`${"a ".repeat(150)}  `), "", "spaces collapse before counting");
});

test("classes are named for the panel, unknown ones as they are", () => {
  assert.equal(classLabel("group"), "Chat custom");
  assert.equal(classLabel("event"), "Event");
  assert.equal(classLabel("hobby"), "hobby");
});

test("a filter by someone with no entries left is anyone's", () => {
  const choices = abouts([memory(1, { people: [{ actor: "user:A", name: "Alice", noted: "Alice" }] })]);
  assert.equal(aboutInEffect("user:A", choices), "user:A");
  assert.equal(aboutInEffect("user:B", choices), anyone);
  assert.equal(aboutInEffect(aboutChat, choices), anyone, "no entry is about the chat itself");
  assert.equal(aboutInEffect(anyone, choices), anyone);
});
