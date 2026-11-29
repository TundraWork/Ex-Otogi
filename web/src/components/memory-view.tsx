import { Toggle } from "@base-ui/react/toggle";
import { ToggleGroup } from "@base-ui/react/toggle-group";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { format } from "date-fns";
import { Check, Ellipsis, Pencil, Plus, ScrollText, Settings2, Trash2 } from "lucide-react";
import { useId, useState } from "react";
import { ApiError, type Schemas } from "@/api/client";
import { LoadError } from "@/components/load-error";
import { Notice } from "@/components/notice";
import { SearchInput } from "@/components/search-input";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogClose,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogPopup,
  DialogTitle,
} from "@/components/ui/dialog";
import { Menu, MenuItem, MenuPopup, MenuTrigger } from "@/components/ui/menu";
import { Select, SelectItem, SelectPopup, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import { Textarea } from "@/components/ui/textarea";
import { toastManager } from "@/components/ui/toast";
import {
  aboutInEffect,
  abouts,
  anyone,
  classLabel,
  forgets,
  type Memory,
  type MemoryBook,
  type MemorySort,
  mostRunes,
  named,
  shown,
  sourceLabel,
  textProblem,
} from "@/lib/memory";
import { cn } from "@/lib/utils";
import { addMemory, editMemory, memoryQuery, removeMemory } from "@/queries/memory";
import { modulesQuery } from "@/queries/modules";

type Chat = Schemas["ChatOutputBody"];

/** MemoryView shows what agents remember of chat, one book at a time, and
 * lets the operator add their own entries and edit or delete any. agent
 * names the book shown, as agent@account; onAgent picks another. */
export function MemoryView({ chat, agent, onAgent }: { chat: Chat; agent?: string; onAgent: (agent: string) => void }) {
  const modules = useQuery(modulesQuery);
  const running = modules.data?.find((m) => m.id === "chat")?.running;
  const memory = useQuery({ ...memoryQuery(chat.id), enabled: running === true });
  const names: Record<string, string> = {};
  for (const p of chat.people_seen) {
    if (p.name) names[p.actor] = p.name;
  }
  if (modules.error && !modules.data) {
    return (
      <Frame>
        <LoadError what="the modules" error={modules.error} retry={() => void modules.refetch()} />
      </Frame>
    );
  }
  // Stopped, as the modules say, or as the memory answers when it stopped
  // since they were read.
  const stopped =
    (modules.data && !running) ||
    (memory.error && !memory.data && memory.error instanceof ApiError && memory.error.status === 503);
  if (memory.error && !memory.data && !stopped) {
    return (
      <Frame>
        <LoadError what="the memory" error={memory.error} retry={() => void memory.refetch()} />
      </Frame>
    );
  }
  if (stopped) {
    return (
      <Frame>
        <Notice tone="warning" title="The chat module isn't running, so its memory can't be shown">
          <p className="mt-0.5">
            Turn it on on the{" "}
            <Link to="/modules/$module" params={{ module: "chat" }} className="underline underline-offset-3">
              chat module's page
            </Link>
            .
          </p>
        </Notice>
      </Frame>
    );
  }
  if (!memory.data) {
    return (
      <Frame>
        <div className="flex flex-col gap-3" aria-busy="true">
          {[0, 1, 2, 3].map((i) => (
            <Skeleton key={i} className="h-14 rounded-xl" />
          ))}
        </div>
      </Frame>
    );
  }
  const books = memory.data.books;
  const key = (b: MemoryBook) => `${b.agent}@${b.account}`;
  const book = books.find((b) => key(b) === agent) ?? books[0];
  if (!book) {
    return (
      <Frame>
        <Empty title="No agent remembers this chat">
          An agent keeps a memory of the chats on its allowlist once its{" "}
          <code className="font-mono text-xs">memory</code> is set in the{" "}
          <SettingsLink>chat module's settings</SettingsLink>.
        </Empty>
      </Frame>
    );
  }
  return (
    <Frame>
      {books.length > 1 && (
        <ToggleGroup
          aria-label="Agents"
          className="mb-3 flex gap-1 overflow-x-auto pb-0.5 [scrollbar-width:thin]"
          value={[key(book)]}
          onValueChange={(v) => v[0] && onAgent(v[0])}
        >
          {books.map((b) => (
            <Toggle key={key(b)} value={key(b)} className={chip}>
              {b.title}
              {b.account !== chat.account && (
                <span className="font-mono text-muted-foreground text-xs">{b.account}</span>
              )}
              <span className="font-mono text-muted-foreground text-xs tabular">{b.entries.length}</span>
              {!b.active && <span className="text-muted-foreground text-xs">not in use</span>}
            </Toggle>
          ))}
        </ToggleGroup>
      )}
      <Book key={key(book)} chat={chat} book={book} names={names} />
    </Frame>
  );
}

const chip =
  "flex shrink-0 items-center gap-1.5 whitespace-nowrap rounded-lg px-2.5 py-1 text-sm text-muted-foreground outline-none transition-colors hover:bg-accent/50 hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring data-pressed:bg-accent data-pressed:font-medium data-pressed:text-foreground";

function Frame({ children }: { children: React.ReactNode }) {
  return <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4 sm:px-6">{children}</div>;
}

function Empty({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <div className="mx-auto max-w-md py-12 text-center">
      <p className="font-medium text-sm">{title}</p>
      <p className="mt-1 text-muted-foreground text-sm">{children}</p>
    </div>
  );
}

function SettingsLink({ children }: { children: React.ReactNode }) {
  return (
    <Link to="/modules/$module" params={{ module: "chat" }} className="underline underline-offset-3">
      {children}
    </Link>
  );
}

/** Book is one agent's memory of the chat: its toolbar and its entries. */
function Book({ chat, book, names }: { chat: Chat; book: MemoryBook; names: Record<string, string> }) {
  const [text, setText] = useState("");
  const [about, setAbout] = useState(anyone);
  const [sort, setSort] = useState<MemorySort>("newest");
  const [adding, setAdding] = useState(false);
  const choices = abouts(book.entries);
  const inEffect = aboutInEffect(about, choices);
  const entries = shown(book.entries, { text, about: inEffect, sort });
  const filtered = text.trim() !== "" || inEffect !== anyone;
  const now = Date.now();
  return (
    <section aria-label={`${book.title}'s memory`}>
      {!book.active && (
        <Notice
          tone="warning"
          title={
            book.account !== chat.account
              ? `${book.title}'s memory of this chat under another bot account, ${book.account}`
              : `${book.title} doesn't keep a memory of this chat now`
          }
          className="mb-3"
        >
          <p className="mt-0.5">
            These entries aren't read. They fade only while {book.title} keeps a memory of any chat. They can be
            deleted, not added to or edited.
          </p>
        </Notice>
      )}
      <div className="mb-3 flex flex-wrap items-center gap-2">
        <SearchInput
          size="sm"
          className="min-w-0 basis-full sm:min-w-40 sm:max-w-64 sm:flex-1 sm:basis-0"
          placeholder="Filter text or names"
          aria-label="Filter entries by text or names"
          value={text}
          onChange={(e) => setText(e.target.value)}
        />
        <Select value={inEffect} onValueChange={(v) => v !== null && setAbout(v)}>
          <SelectTrigger size="sm" className="w-auto min-w-32" aria-label="Who entries are about">
            <SelectValue>
              {(v: string) =>
                v === anyone ? "About anyone" : (choices.find((c) => c.value === v)?.label ?? "About anyone")
              }
            </SelectValue>
          </SelectTrigger>
          <SelectPopup>
            <SelectItem value={anyone}>About anyone</SelectItem>
            {choices.map((c) => (
              <SelectItem key={c.value} value={c.value}>
                <span className="flex w-full items-baseline justify-between gap-3">
                  <span className="truncate">{c.label}</span>
                  <span className="font-mono text-muted-foreground text-xs tabular">{c.count}</span>
                </span>
              </SelectItem>
            ))}
          </SelectPopup>
        </Select>
        <Select value={sort} onValueChange={(v) => v !== null && setSort(v as MemorySort)}>
          <SelectTrigger size="sm" className="w-auto min-w-32" aria-label="Order">
            <SelectValue>{(v: string) => (v === "fading" ? "Fading first" : "Newest first")}</SelectValue>
          </SelectTrigger>
          <SelectPopup>
            <SelectItem value="newest">Newest first</SelectItem>
            <SelectItem value="fading">Fading first</SelectItem>
          </SelectPopup>
        </Select>
        <div className="ms-auto flex items-center gap-1">
          <Button
            size="sm"
            variant="ghost"
            render={
              <Link to="/events" search={{ view: "records", conversation: chat.conversation, kind: "chat.memory" }} />
            }
          >
            <ScrollText /> History
          </Button>
          <Button size="sm" variant="ghost" render={<Link to="/modules/$module" params={{ module: "chat" }} />}>
            <Settings2 /> Settings
          </Button>
          {book.active && (
            <Button size="sm" onClick={() => setAdding(true)}>
              <Plus /> Add
            </Button>
          )}
        </div>
      </div>
      {book.entries.length === 0 ? (
        <Empty title={`${book.title} remembers nothing of this chat yet`}>
          Messages are taken into memory once they leave {book.title}'s sight, a batch at a time, so a new chat takes a
          while. You can add entries of your own now.
        </Empty>
      ) : entries.length === 0 ? (
        <div className="py-12 text-center">
          <p className="text-muted-foreground text-sm">No entries match.</p>
          {filtered && (
            <Button
              size="sm"
              variant="outline"
              className="mt-3"
              onClick={() => {
                setText("");
                setAbout(anyone);
              }}
            >
              Clear the filter
            </Button>
          )}
        </div>
      ) : (
        <ul className="divide-y divide-border/80 rounded-2xl surface-raised px-4">
          {entries.map((m) => (
            <Entry key={m.id} chat={chat} book={book} memory={m} names={names} now={now} />
          ))}
        </ul>
      )}
      <AddDialog chat={chat} book={book} open={adding} onClose={() => setAdding(false)} />
    </section>
  );
}

/** Entry is one memory: its text, who it is about, and when it fades, or
 * the form editing it. */
function Entry({
  chat,
  book,
  memory: m,
  names,
  now,
}: {
  chat: Chat;
  book: MemoryBook;
  memory: Memory;
  names: Record<string, string>;
  now: number;
}) {
  const [editing, setEditing] = useState(false);
  const [removing, setRemoving] = useState(false);
  const operators = m.source === "panel";
  const people = named(m);
  const fades = forgets(m, now);
  return (
    <li className="group py-3">
      {editing ? (
        <EditForm chat={chat} book={book} memory={m} onDone={() => setEditing(false)} />
      ) : (
        <div className="flex items-start gap-3">
          <div className="min-w-0 flex-1">
            <p className="text-pretty text-sm leading-relaxed">{m.text}</p>
            <p className="mt-1 flex flex-wrap items-center gap-x-1.5 text-muted-foreground text-xs">
              <span>
                {people.length === 0
                  ? "The chat itself"
                  : people.map((p, i) => (
                      <span key={p.actor}>
                        {i > 0 && ", "}
                        <span className="text-foreground/80">{p.name}</span>
                        {p.noted && <span title="The name noted with it"> (noted as {p.noted})</span>}
                      </span>
                    ))}
              </span>
              {m.class && (
                <>
                  <Dot />
                  <span>{classLabel(m.class)}</span>
                </>
              )}
              <Dot />
              <span>{sourceLabel(m, names)}</span>
              <Dot />
              <time dateTime={m.noted_at} title={format(new Date(m.noted_at), "yyyy-MM-dd HH:mm")}>
                {format(new Date(m.noted_at), "MMM d")}
              </time>
            </p>
            <Fading kept={operators} clarity={m.clarity} fades={fades} className="mt-1.5 sm:hidden" />
          </div>
          <div className="flex flex-none items-center gap-2 pt-0.5">
            <Fading kept={operators} clarity={m.clarity} fades={fades} className="max-sm:hidden" />
            <Menu>
              <MenuTrigger
                render={
                  <Button
                    size="icon-xs"
                    variant="ghost"
                    aria-label="Actions"
                    className="sm:opacity-0 sm:group-hover:opacity-100 sm:focus-visible:opacity-100 sm:data-popup-open:opacity-100"
                  />
                }
              >
                <Ellipsis />
              </MenuTrigger>
              <MenuPopup align="end">
                {book.active && (
                  <MenuItem onClick={() => setEditing(true)}>
                    <Pencil /> Edit
                  </MenuItem>
                )}
                <MenuItem variant="destructive" onClick={() => setRemoving(true)}>
                  <Trash2 /> Delete
                </MenuItem>
              </MenuPopup>
            </Menu>
          </div>
        </div>
      )}
      <RemoveDialog chat={chat} book={book} memory={m} open={removing} onClose={() => setRemoving(false)} />
    </li>
  );
}

/** Fading says how an entry fades: its clarity and about when it will be
 * forgotten, or Kept for the operator's, which never are. Beside the entry
 * on a wide screen, under it on a narrow one. */
function Fading({
  kept,
  clarity,
  fades,
  className,
}: {
  kept: boolean;
  clarity?: number;
  fades?: string;
  className?: string;
}) {
  if (kept) {
    return <span className={cn("block text-muted-foreground text-xs", className)}>Kept</span>;
  }
  return (
    <span
      className={cn("flex items-center gap-2 text-muted-foreground text-xs", className)}
      title={`Forgotten ${fades ?? ""} unless it comes up again`}
    >
      <Clarity value={clarity ?? 1} />
      <span className="tabular">{fades}</span>
    </span>
  );
}

function Dot() {
  return <span aria-hidden="true">·</span>;
}

/** Clarity is how clearly an entry is remembered, from the floor it is
 * forgotten under, 0.2, to 1. */
function Clarity({ value }: { value: number }) {
  const filled = Math.max(0, Math.min(1, (value - 0.2) / 0.8));
  return (
    <span
      role="img"
      aria-label={`Clarity ${value.toFixed(2)}`}
      className="relative inline-block h-1.5 w-10 overflow-hidden rounded-full bg-muted"
    >
      <span className="absolute inset-y-0 left-0 rounded-full bg-foreground/55" style={{ width: `${filled * 100}%` }} />
    </span>
  );
}

/** PeoplePicker picks who an entry is about from the people seen in the
 * chat; none is the chat itself. */
function PeoplePicker({
  chat,
  value,
  onChange,
}: {
  chat: Chat;
  value: Record<string, string>;
  onChange: (value: Record<string, string>) => void;
}) {
  const [filter, setFilter] = useState("");
  const label = useId();
  // Everyone seen, by ID when the directory knows no name, and first anyone
  // picked who isn't among them, as one of the operator's entries may be
  // about someone not seen lately, so they show and can be unpicked. A
  // name is what is sent; the module names one sent without by their ID.
  const seen = chat.people_seen.map((p) => ({ actor: p.actor, name: p.name ?? "" }));
  const everyone = [
    ...Object.keys(value)
      .filter((a) => !seen.some((p) => p.actor === a))
      .map((a) => ({ actor: a, name: value[a] ?? "" })),
    ...seen,
  ];
  const f = filter.trim().toLowerCase();
  const offered = everyone.filter(
    (p) => value[p.actor] !== undefined || f === "" || (p.name || p.actor).toLowerCase().includes(f),
  );
  return (
    <div className="flex flex-col gap-1.5">
      <span id={label} className="font-medium text-sm">
        About
      </span>
      {everyone.length > 12 && (
        <SearchInput
          size="sm"
          placeholder="Find someone"
          aria-label="Find someone"
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
        />
      )}
      <ToggleGroup
        aria-labelledby={label}
        multiple
        className="flex max-h-36 flex-wrap gap-1 overflow-y-auto"
        value={Object.keys(value)}
        onValueChange={(actors) => {
          const next: Record<string, string> = {};
          for (const a of actors) {
            next[a] = value[a] ?? everyone.find((p) => p.actor === a)?.name ?? "";
          }
          onChange(next);
        }}
      >
        {offered.map((p) => (
          <Toggle
            key={p.actor}
            value={p.actor}
            className={cn(chip, "border border-input data-pressed:border-foreground/30")}
          >
            {value[p.actor] !== undefined && <Check className="size-3.5" aria-hidden="true" />}
            {p.name || <span className="font-mono text-xs">{p.actor}</span>}
          </Toggle>
        ))}
      </ToggleGroup>
      <p className="text-muted-foreground text-xs">
        {Object.keys(value).length === 0
          ? "About no one: the chat itself, so it may be brought to any reply."
          : "Brought to a reply only when one of them is in the conversation."}
      </p>
    </div>
  );
}

function AddDialog({
  chat,
  book,
  open,
  onClose,
}: {
  chat: Chat;
  book: MemoryBook;
  open: boolean;
  onClose: () => void;
}) {
  const queryClient = useQueryClient();
  const [text, setText] = useState("");
  const [people, setPeople] = useState<Record<string, string>>({});
  const [touched, setTouched] = useState(false);
  const problem = textProblem(text);
  const add = useMutation({
    // Its error shows where it happened, so not again as a toast.
    meta: { quiet: true },
    mutationFn: () => addMemory(chat.id, book.agent, text, people),
    onSuccess: () => {
      toastManager.add({ type: "success", title: `Added to ${book.title}'s memory` });
      onClose();
    },
    onSettled: () => queryClient.invalidateQueries({ queryKey: memoryQuery(chat.id).queryKey }),
  });
  return (
    <Dialog
      open={open}
      onOpenChange={(o) => {
        if (!o) {
          add.reset();
          onClose();
        }
      }}
      // Once added, the form empties when it has closed, not while it
      // fades; closed otherwise, it keeps what was written.
      onOpenChangeComplete={(o) => {
        if (!o && add.isSuccess) {
          setText("");
          setPeople({});
          setTouched(false);
          add.reset();
        }
      }}
    >
      <DialogPopup className="sm:max-w-lg">
        <form
          onSubmit={(e) => {
            e.preventDefault();
            setTouched(true);
            if (!problem) add.mutate();
          }}
        >
          <DialogHeader>
            <DialogTitle>Add to {book.title}'s memory</DialogTitle>
            <DialogDescription>
              An entry of yours is never forgotten, and batches of messages don't change it. You can edit or delete it
              later.
            </DialogDescription>
          </DialogHeader>
          <div className="flex flex-col gap-4 px-6 pb-2">
            <div className="flex flex-col gap-1.5">
              <label htmlFor="memory-text" className="font-medium text-sm">
                What to remember
              </label>
              <Textarea
                id="memory-text"
                value={text}
                rows={3}
                aria-invalid={(touched && Boolean(problem)) || undefined}
                aria-describedby="memory-text-help"
                onChange={(e) => setText(e.target.value)}
              />
              <p
                id="memory-text-help"
                className={cn("text-xs", touched && problem ? "text-destructive-foreground" : "text-muted-foreground")}
              >
                {touched && problem
                  ? problem
                  : `One sentence, at most ${mostRunes} characters. Name people rather than "he" or "she".`}
              </p>
            </div>
            <PeoplePicker chat={chat} value={people} onChange={setPeople} />
            {add.error && <p className="text-destructive-foreground text-sm">{add.error.message}</p>}
          </div>
          <DialogFooter>
            <DialogClose render={<Button variant="ghost" />}>Cancel</DialogClose>
            <Button type="submit" loading={add.isPending}>
              Add
            </Button>
          </DialogFooter>
        </form>
      </DialogPopup>
    </Dialog>
  );
}

/** EditForm edits an entry in place: its text, and for the operator's, who
 * it is about. */
function EditForm({
  chat,
  book,
  memory: m,
  onDone,
}: {
  chat: Chat;
  book: MemoryBook;
  memory: Memory;
  onDone: () => void;
}) {
  const queryClient = useQueryClient();
  const operators = m.source === "panel";
  const [text, setText] = useState(m.text);
  const [people, setPeople] = useState<Record<string, string>>(() =>
    Object.fromEntries(m.people.map((p) => [p.actor, p.noted])),
  );
  const problem = textProblem(text);
  const save = useMutation({
    // Its error shows where it happened, so not again as a toast.
    meta: { quiet: true },
    mutationFn: () => editMemory(chat.id, book.agent, m.id, text, operators ? people : undefined),
    onSuccess: () => {
      toastManager.add({ type: "success", title: "Entry saved" });
      onDone();
    },
    onSettled: () => queryClient.invalidateQueries({ queryKey: memoryQuery(chat.id).queryKey }),
  });
  return (
    <form
      className="flex flex-col gap-3"
      onSubmit={(e) => {
        e.preventDefault();
        if (!problem) save.mutate();
      }}
    >
      <Textarea
        value={text}
        rows={2}
        aria-label="The entry's text"
        aria-invalid={Boolean(problem) || undefined}
        aria-describedby={`memory-edit-${m.id}`}
        autoFocus
        onChange={(e) => setText(e.target.value)}
        onKeyDown={(e) => e.key === "Escape" && onDone()}
      />
      <p
        id={`memory-edit-${m.id}`}
        className={cn("text-xs", problem ? "text-destructive-foreground" : "text-muted-foreground")}
      >
        {problem ||
          (operators
            ? "Yours: never forgotten, and no batch changes it."
            : `Still ${book.title}'s after the edit: it fades as before, and a later batch may rewrite it. To keep it as it is, add it as yours and delete this one.`)}
      </p>
      {operators && <PeoplePicker chat={chat} value={people} onChange={setPeople} />}
      {save.error && <p className="text-destructive-foreground text-sm">{save.error.message}</p>}
      <div className="flex gap-2">
        <Button type="submit" size="sm" loading={save.isPending}>
          Save
        </Button>
        <Button type="button" size="sm" variant="ghost" onClick={onDone}>
          Cancel
        </Button>
      </div>
    </form>
  );
}

function RemoveDialog({
  chat,
  book,
  memory: m,
  open,
  onClose,
}: {
  chat: Chat;
  book: MemoryBook;
  memory: Memory;
  open: boolean;
  onClose: () => void;
}) {
  const queryClient = useQueryClient();
  const remove = useMutation({
    // Its error shows where it happened, so not again as a toast.
    meta: { quiet: true },
    mutationFn: () => removeMemory(chat.id, book.agent, m.id),
    onSuccess: () => {
      toastManager.add({ type: "success", title: "Entry deleted" });
      onClose();
    },
    onError: (err) => toastManager.add({ type: "error", title: "The entry wasn't deleted", description: err.message }),
    onSettled: () => queryClient.invalidateQueries({ queryKey: memoryQuery(chat.id).queryKey }),
  });
  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogPopup className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Delete this entry?</DialogTitle>
          <DialogDescription>
            {book.title} will no longer remember: “{m.text}”
          </DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <DialogClose render={<Button variant="ghost" />}>Keep it</DialogClose>
          <Button variant="destructive" loading={remove.isPending} onClick={() => remove.mutate()}>
            Delete
          </Button>
        </DialogFooter>
      </DialogPopup>
    </Dialog>
  );
}
