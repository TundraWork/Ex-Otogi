import type { Schemas } from "@/api/client";

// What the chat page's Memory view shows of an agent's memory of a chat:
// who each entry is about, which entries a filter leaves, in which order,
// and how long each has before it is forgotten.

export type Memory = Schemas["Memory"];
export type MemoryBook = Schemas["MemoryBook"];

/** aboutChat is the filter for entries about the chat itself, about no one. */
export const aboutChat = "chat";

/** anyone is the filter that leaves every entry, whoever it is about. */
export const anyone = "";

export type MemorySort = "newest" | "fading";

/** Named is someone an entry is about: what they go by now, as the agent
 * is told, and the name noted with the entry when that differs. */
export type Named = { actor: string; name: string; noted?: string };

/** named is who m is about. */
export function named(m: Memory): Named[] {
  return m.people.map((p) =>
    p.name !== p.noted ? { actor: p.actor, name: p.name, noted: p.noted } : { actor: p.actor, name: p.name },
  );
}

/** About is a choice of the filter by person: an actor, or aboutChat, with
 * how many entries it leaves. */
export type About = { value: string; label: string; count: number };

/** abouts are the people book's entries are about, most entries first,
 * then the chat's own when there are any. */
export function abouts(entries: Memory[]): About[] {
  const people = new Map<string, About>();
  let chat = 0;
  for (const m of entries) {
    if (m.people.length === 0) {
      chat++;
    }
    for (const p of named(m)) {
      const a = people.get(p.actor) ?? { value: p.actor, label: p.name, count: 0 };
      a.count++;
      people.set(p.actor, a);
    }
  }
  const out = [...people.values()].sort((a, b) => b.count - a.count || a.label.localeCompare(b.label));
  return chat > 0 ? [...out, { value: aboutChat, label: "The chat itself", count: chat }] : out;
}

/** aboutInEffect is the filter by person that applies: about, unless it
 * is someone none of choices is, as when their last entry was deleted or
 * moved to someone else, and then anyone. */
export function aboutInEffect(about: string, choices: About[]): string {
  return about === anyone || choices.some((c) => c.value === about) ? about : anyone;
}

/** shown are the entries a filter leaves, in order: text matches an entry's
 * text or the names of who it is about, now or as noted; about is anyone,
 * aboutChat, or an actor. Newest puts those noted last first; fading, those
 * to be forgotten soonest, the operator's, which never are, last. */
export function shown(entries: Memory[], filter: { text: string; about: string; sort: MemorySort }): Memory[] {
  const text = filter.text.trim().toLowerCase();
  const out = entries.filter((m) => {
    if (filter.about === aboutChat && m.people.length > 0) {
      return false;
    }
    if (filter.about !== anyone && filter.about !== aboutChat && !m.people.some((p) => p.actor === filter.about)) {
      return false;
    }
    if (text === "") {
      return true;
    }
    const words = [m.text, ...named(m).flatMap((p) => [p.name, p.noted ?? ""])];
    return words.some((w) => w.toLowerCase().includes(text));
  });
  const at = (s: string | undefined) => (s ? Date.parse(s) : Number.POSITIVE_INFINITY);
  return out.sort((a, b) =>
    filter.sort === "fading"
      ? at(a.forgets_at) - at(b.forgets_at) || b.id - a.id
      : Date.parse(b.noted_at) - Date.parse(a.noted_at) || b.id - a.id,
  );
}

const day = 86_400_000;

/** forgets says when m will be forgotten unless it comes up again: in
 * about how many days, weeks past a fortnight, months past two; undefined
 * for the operator's, which never are. */
export function forgets(m: Memory, now: number): string | undefined {
  if (!m.forgets_at) {
    return undefined;
  }
  const days = (Date.parse(m.forgets_at) - now) / day;
  if (days < 1) {
    return "within a day";
  }
  if (days < 14) {
    const n = Math.round(days);
    return `in about ${n} ${n === 1 ? "day" : "days"}`;
  }
  if (days < 60) {
    return `in about ${Math.round(days / 7)} weeks`;
  }
  return `in about ${Math.round(days / 30)} months`;
}

/** sourceLabel says how m was first written, naming who added it, or who
 * asked, each platform:actor by names, the chat's people_seen by actor,
 * then by the name m noted them by, then by their ID. */
export function sourceLabel(m: Memory, names: Record<string, string>): string {
  switch (m.source) {
    case "panel":
      return m.added_by ? `Added by ${m.added_by}` : "Added in the panel";
    case "remember": {
      if (!m.added_by) {
        return "Asked in the chat";
      }
      const who = m.added_by.split(", ").map((id) => {
        const actor = id.slice(id.indexOf(":") + 1);
        return names[actor] || m.people.find((p) => p.actor === actor)?.name || actor;
      });
      return `Asked by ${who.join(", ")}`;
    }
    default:
      return "Noted from the chat";
  }
}

// The classes the chat module sorts what it notes into, by how long each
// is kept, as the panel names them.
const classLabels: Record<string, string> = {
  person: "Personal",
  group: "Chat custom",
  agent: "For the agent",
  event: "Event",
  news: "News",
};

/** classLabel names the class an entry was noted as; one the panel doesn't
 * know is shown as it is. */
export function classLabel(c: string): string {
  return classLabels[c] ?? c;
}

/** mostRunes is the most an entry of the operator's may say. */
export const mostRunes = 300;

/** textProblem says what is wrong with text for an entry, or "". */
export function textProblem(text: string): string {
  const t = text.trim().split(/\s+/).join(" ");
  if (t === "") {
    return "Write what to remember.";
  }
  const n = [...t].length;
  return n > mostRunes ? `${n} characters; at most ${mostRunes}.` : "";
}
