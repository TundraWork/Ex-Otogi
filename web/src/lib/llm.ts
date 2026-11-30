// The providers in Models and their models, as the settings that name them
// see them. A field of format llm-provider names a provider of language
// models, and one of format decision-provider a provider of decision models;
// one of format llm-model or decision-model names a model of the provider
// the field named provider beside it names, and one of llm-thinking a
// thinking level of that model. The lists are offered, never enforced: the
// server decides what saves.

/** Model is a model as a provider's list describes it: only the ID is sure. */
export type Model = {
  id: string;
  display_name?: string;
  input_tokens?: number;
  output_tokens?: number;
  context_tokens?: number;
  input_modalities?: string[] | null;
  thinking_levels?: string[] | null;
};

/** Use is what a provider offers: language models, decision models. */
export type Use = "language" | "decision";

/** Provider is a configured provider with the models last fetched from it:
 * its language models, and its decision models. */
export type Provider = {
  name: string;
  kind: "gemini" | "openai" | "typesafe";
  uses: Use[];
  fetched_at?: string;
  fetched_by?: string;
  models: Model[];
  decision_models: Model[];
};

/** kinds names the kinds of provider. */
export const kinds = { gemini: "Gemini", openai: "OpenAI-compatible", typesafe: "TypeSafe" } as const;

/** aKind names one provider of a kind in a sentence: "an OpenAI-compatible". */
export const aKind = { gemini: "a Gemini", openai: "an OpenAI-compatible", typesafe: "a TypeSafe" } as const;

/** uses names what providers offer, as a list of them says it. */
export const uses = { language: "Language models", decision: "Decisions" } as const;

/** fieldUse is what a field of one of the provider and model formats names:
 * a provider or a model, and of which use. Other formats name neither. */
export function fieldUse(format: string | undefined): { names: "provider" | "model"; use: Use } | undefined {
  switch (format) {
    case "llm-provider":
      return { names: "provider", use: "language" };
    case "decision-provider":
      return { names: "provider", use: "decision" };
    case "llm-model":
      return { names: "model", use: "language" };
    case "decision-model":
      return { names: "model", use: "decision" };
  }
  return undefined;
}

/** modelsOf is a provider's models of a use, as last fetched. */
export function modelsOf(p: Provider, use: Use): Model[] {
  return use === "decision" ? p.decision_models : p.models;
}

/** sibling is the path of the field named key in the object of the field at path. */
export function sibling(path: string, key: string): string {
  return path.replace(/[^.[\]]+$/, key);
}

/** providerChoices are the providers a field of a use can name: the
 * configured ones that offer it, and the one it names now when that is not
 * one of them, with the provider when it is configured for another use. */
export function providerChoices(
  providers: Provider[],
  value: string,
  use: Use,
): { name: string; provider?: Provider }[] {
  const offering = providers.filter((p) => p.uses.includes(use));
  const out: { name: string; provider?: Provider }[] = offering.map((p) => ({ name: p.name, provider: p }));
  if (value && !offering.some((p) => p.name === value))
    out.push({ name: value, provider: providers.find((p) => p.name === value) });
  return out;
}

const plural = (n: number, one: string) => `${n} ${one}${n === 1 ? "" : "s"}`;

/** providerSummary says how many models of a use were fetched from a
 * provider, and its kind: the count first, as the part a narrow select
 * keeps. */
export function providerSummary(p: Provider, use: Use): string {
  return `${p.fetched_at ? plural(modelsOf(p, use).length, "model") : "No list"} · ${kinds[p.kind]}`;
}

/** ModelState is a model field's value against its provider's list. */
export type ModelState =
  | { kind: "empty" }
  | { kind: "no-list" }
  | { kind: "listed"; model: Model }
  | { kind: "unlisted"; fetchedAt: string };

/** modelState finds a model field's value in its provider's list of a use. */
export function modelState(value: string, provider: Provider | undefined, use: Use = "language"): ModelState {
  if (!value) return { kind: "empty" };
  if (!provider?.fetched_at) return { kind: "no-list" };
  const model = modelsOf(provider, use).find((m) => m.id === value);
  return model ? { kind: "listed", model } : { kind: "unlisted", fetchedAt: provider.fetched_at };
}

/** matches says whether a model's ID or display name has the text typed. */
export function matches(m: Model, query: string): boolean {
  const q = query.trim().toLowerCase();
  return m.id.toLowerCase().includes(q) || (m.display_name ?? "").toLowerCase().includes(q);
}

const compact = new Intl.NumberFormat("en", { notation: "compact" });

/** limits reads a model's token limits shortly: 1M in · 66K out. */
export function limits(m: Model): string {
  return [
    m.input_tokens && `${compact.format(m.input_tokens)} in`,
    m.context_tokens && `${compact.format(m.context_tokens)} context`,
    m.output_tokens && `${compact.format(m.output_tokens)} out`,
  ]
    .filter(Boolean)
    .join(" · ");
}

/** takesImages says whether a model takes images; undefined when its list does not say. */
export function takesImages(m: Model): boolean | undefined {
  return m.input_modalities?.length ? m.input_modalities.includes("image") : undefined;
}

/** thinkingNote says why a thinking level may not work with a model: its
 * list gives the levels it accepts, and this is not one. */
export function thinkingNote(level: string, m: Model | undefined): string | undefined {
  if (!m?.thinking_levels?.length || m.thinking_levels.includes(level)) return undefined;
  return `${m.id} does not list it`;
}

/** toolModules are the modules that offer agents tools, the service
 * llm.tools/<id>, with whether each runs: chat can use only a running one's. */
export function toolModules(modules: { id: string; running: boolean; provides: string[] }[]) {
  return modules.filter((m) => m.provides.includes(`llm.tools/${m.id}`)).map(({ id, running }) => ({ id, running }));
}
