# Architecture

## Style

Ex-Otogi is one Go process: drivers, kernel, modules, management plane, and SQLite storage. Boundaries are package boundaries, not network boundaries. Adding a broker, sidecar, or separate service needs evidence that one process cannot do the job.

## Layers and dependencies

```text
cmd/otogi (composition root) ──> everything
internal/kernel      ──> pkg/otogi
modules/*            ──> pkg/otogi
internal/adapter/*   ──> pkg/otogi
pkg/otogi            ──> standard library only
```

- **`pkg/otogi`, contracts:** protocol-neutral event, content, and messaging values, plus the module SDK interfaces.
- **`internal/kernel`:** admission, routing to modules, invocation, panic containment, lifecycle.
- **`modules/*`:** bot behavior, written only against `pkg/otogi`.
- **`internal/adapter/*`:** platform drivers and infrastructure (storage, management HTTP, and so on). Adapters translate I/O. They do not make routing or module decisions.
- **`cmd/otogi`:** loads configuration, constructs everything, and runs the process lifecycle.

Kernel, modules, and adapters import only `pkg/...` from this repository: `pkg/otogi`, helper libraries for modules such as `pkg/markdown` (Markdown to and from rich text), and contract packages such as `pkg/llm` (language model providers) and `pkg/decision` (yes/no judgments and scores). Third-party libraries are welcome anywhere except `pkg/otogi`, which stays standard-library-only so the module SDK carries no dependency baggage; platform and provider SDKs stay inside their adapter (gotd in `internal/adapter/telegram`, the Gemini SDK in `internal/adapter/gemini`). Sub-packages of one adapter may import each other. depguard rules in `.golangci.yml` enforce this as part of `make lint`. Tests may import collaborators, such as the real kernel, for integration tests.

## Language model providers

Modules that use language models depend only on `pkg/llm`: `Provider.Generate` takes a conversation of `otogi.Message` turns and streams back the reply as `otogi.Message` (rich text and any generated images). The composition root builds the providers of the language model settings, again each time they are saved (`internal/adapter/gemini` for each Gemini provider, and `internal/adapter/openai` for each service that speaks the OpenAI Chat Completions API, such as DeepSeek) and hands module factories a lookup by name, so several modules share one provider. A provider's own encoding of a model turn (`llm.Native`: Gemini's steps, a Chat Completions service's assistant message) goes back to that provider exactly; another provider reads the turn's content. A provider records every call itself, attributed to the module and event through `otogi.WorkFrom(ctx)`; it keeps no state, and conversations live in the calling module's own storage.

## Decisions

Modules that ask yes/no questions or scores about a conversation depend only on `pkg/decision`. The decision module (`modules/decision`) provides `decision.Service`, answered by the decision models its settings name, tried in order, each of a `decision.Provider`, such as TypeSafe's (`internal/adapter/typesafe`), built from the `models` section and found by name as language model providers are; a module that asks lists it in `Requires` and looks it up with `otogi.Lookup[decision.Decider]`. The decision module records every request, attributed to the asking module and its event through `otogi.WorkFrom(ctx)`. The chat module asks for agents with `judge` settings: whether a group message no trigger caught talks to the agent, and with `judge.addressees` to whom else.

## Platform types stay in their adapter

gotd and the generated `tg` types are imported only under `internal/adapter/telegram`. The same applies to every future platform SDK. Drivers convert platform payloads to `pkg/otogi` rich events before anything else sees them. Platform-specific state (update sequence state, access hashes, the session) is owned by the driver.

Platform details that modules occasionally need travel as extension data on the rich event. Modules never receive SDK types.

## Composition

`cmd/otogi` is the only place that picks concrete implementations. It:

1. loads and validates the configuration file;
2. constructs storage, drivers, modules, the management plane, and the kernel;
3. starts them in dependency order and reports readiness;
4. on shutdown, drains and stops them in reverse order.

Constructors do no I/O and start no goroutines; `Start` does. Modules and drivers are registered explicitly in code. There is no init-time registration, filesystem discovery, or service locator.

## Persistence

SQLite on local disk is the store. Each component that persists data owns its own schema and queries; others go through its API, never its tables. Transactions start and end inside the owning component. Today's owners:

- the Telegram adapter, for its durable inbox, gotd update state, peer access hashes, message locators, sent messages, and gaps (one database per account; migrations via goose);
- the event log (see `observability.md`), when implemented.

## Data flow

1. A driver receives a platform update, durably records it, and converts it to a rich event.
2. The driver submits the event to the kernel and marks it done when the kernel reports completion.
3. The kernel routes the event to subscribed modules.
4. Modules act through `Invocation` capabilities; the kernel turns each into an `otogi.Effect` (with an idempotency key) and routes it to the right driver's `Apply`.
5. Each step is recorded in the event log.

Adapters translate SDK errors into `pkg/otogi` errors once. Kernel and modules never inspect SDK error types.
