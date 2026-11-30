# Runtime

## Events

An event is an immutable `pkg/otogi` value with:

- a kernel-assigned event ID;
- platform, account, and conversation scope;
- the platform's own event ID when it has one;
- an action (created, edited, deleted, reaction, membership, and so on);
- timestamps, actor, and relations (reply, thread, edit target, and so on);
- a rich content graph of ordered typed parts (text with annotations, media, files, embeds, and unknown platform data kept as extensions).

The model is designed against Telegram, Matrix, XMPP, Discord, and QQ, so one module sees the same shapes whichever platform the event came from. What has no shape there yet stays platform data a module that knows it may read: QQ keeps a shared card's `ark_data` (a mini-program share, say: its type, name, and fields), as it came, as the extension `ark` (namespace `qq`) of the text QQ words the card in.

## Delivery

Delivery is at-least-once from the platform to modules:

1. The driver writes each inbound update to its durable inbox before the platform library records the update as received. For Telegram, the inbox write happens inside gotd's update handler, which runs before gotd saves its position.
2. A dispatcher converts inbox rows to events in arrival order and submits them to the kernel without waiting.
3. When the kernel reports an event finished, the driver marks its row done. After a crash, unfinished rows are dispatched again, with the same event IDs.

Because events can be replayed, outbound effects carry an idempotency key derived from (event ID, module, effect slot). A driver that records sends by key does not repeat a send on replay, and returns the original message reference. Telegram also derives `random_id` from the key, so a resend after a crash is rejected by Telegram as a duplicate. Modules with their own side effects use the same key.

A streamed message (`Invocation.Stream`) is keyed the same way, and each platform message it sends is recorded under that key plus its position. A replayed event therefore rewrites the stream into the messages it already sent instead of sending new ones. The kernel owns every stream a unit of work opens: if the module returns, fails, panics, or times out with a stream still open, the kernel closes it with its last content under its own short timeout.

Missed platform history is the driver's job. Telegram, for example, fetches updates it missed while offline. If history cannot be recovered, the driver records a gap in the event log and keeps running; it does not block the bot.

## Pipeline, ordering, and concurrency

`Submit` validates an event, takes one of `MaxInFlight` slots (blocking under the caller's context when none is free), and runs the middleware chain synchronously in registration order. Middleware may modify or drop the event; drops are recorded. The event then fans out into one delivery per subscribed module.

Each delivery goes into a lane keyed by (module, platform, account, conversation). A pool of kernel-owned workers runs lanes, one delivery at a time per lane. So a module sees one conversation's events in order, while different conversations, and different modules on the same event, run in parallel. A slow module delays only its own lane. A module may declare `OrderNone` to run every delivery independently.

Which modules receive an event: if the event carries a command (set by the command parser middleware, from the general settings' `command_prefixes` as they are when the event comes, or by a driver) that a module declares, only that module; otherwise every module subscribed to the event's action. Each module's filter applies in both cases; by default it admits incoming events only, so modules never see, and answer, the account's own messages. A module whose "ignore bots" switch is on, as it is unless the operator turns it off, receives no event from a bot account either.

Modules are independent: there is no order between modules for the same event. Anything that must happen before all modules belongs in middleware.

When every delivery of an event has finished, the kernel calls the driver's `done` callback with the outcome.

## Jobs and timers

Besides events, module work comes from jobs (`Host.Schedule`, cron or `@every` specs, in memory) and persistent timers (`Host.SetTimer`, stored in `modules.sqlite`). A kernel-owned clock checks both once a second while the kernel is ready. Each run is a delivery in its own lane per (module, job name or timer key), with the same timeout, panic containment, and event log records as events; its `Invocation.Origin` names the job or timer, and effects are keyed by the run ID (job name and scheduled time, or timer key and due time).

A job run is skipped while the previous run of the same job is still pending, so slow jobs never pile up; runs missed while the process was down are not replayed. A timer is deleted after its run succeeds. A run that fails is tried again after a minute, then after waits that double each time (2, 4, 8, 16, 32 minutes), keeping its run ID; when the seventh attempt fails, 63 minutes after the timer was due, the timer is deleted and a `timer.failed` record keeps its key, due time, last error, and payload. Setting a timer again under the same key starts its attempts over; a timer that came due while the process was down fires on start. Timers of modules that are not enabled stay stored until the module is enabled again.

## Queues

Every queue has a fixed capacity and one owner. When a queue is full, the producer either gets an explicit capacity error or blocks under its context. A driver with a durable inbox simply leaves the work in the inbox and retries later. Nothing is dropped silently.

## Context

Blocking and long-lived operations take `context.Context` first and return promptly when it is cancelled. Background work runs under its component's lifecycle context. Cleanup that must outlive a cancelled request gets its own bounded context.

## Component lifecycle

Long-lived components (kernel, drivers, management plane) follow:

```text
new -> starting -> ready -> draining -> stopped
          \          \         \
           +-------> failed ----+-> stopped
```

- `Start(ctx)` runs once and returns when the component can serve or has failed.
- A required component failing after start is recorded with its cause and triggers graceful process shutdown with a non-zero exit.
- `Drain(ctx)` stops taking new work and lets accepted work finish.
- `Stop(ctx)` releases everything, is safe to call more than once, and works from any state.

Components are not restarted in-process. The process supervisor (systemd, a container runtime) restarts the process.

Modules are the exception: a running kernel's module set can change (`Kernel.Reconfigure`). The kernel never restarts a module instance. It starts a new one, and from then on every delivery goes to the new instance, after the old instance's deliveries in the same conversation. The old instance finishes its deliveries in flight and is then stopped. If the new instance fails to start, the old one keeps running. A module whose services others hold is replaced together with them (`Kernel.Dependents`).

## Goroutines

Every goroutine has an owner that can cancel it and waits for it on stop. Blocking channel operations also select on cancellation. Only the producer closes a channel. No detached goroutines.

## Panics and errors

The kernel recovers module panics per delivery and records the panic and stack (in the process log until the event log exists); other deliveries continue. Each delivery also has a timeout (default 10 minutes, overridable per module) that cancels its context. Drivers recover panics in their goroutines and fail their lifecycle with the panic as cause.

An error is handled once: returned, translated at a boundary, or recorded as a failed outcome. Logging alone does not handle an error.

## Shutdown

On SIGINT or SIGTERM:

1. mark the process not ready;
2. stop drivers from taking new platform input;
3. drain the kernel within the drain timeout;
4. stop components in reverse start order;
5. exit 0 on a clean stop and non-zero otherwise.

A second signal forces immediate exit. With a durable inbox, unfinished events are replayed on the next start.
