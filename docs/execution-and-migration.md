# Migrate to Go SDK 0.19.0

## From 0.9

- Call `client.Schedules.Handle(id).Archive(ctx, etag)` and `client.Assets.Handle(id).Retire(ctx, etag)`. Both commands return the updated resource and its new version.
- Use `client.Threads.Handle(id).Browsers.Get(ctx)` to read browser bindings or `.Replace(ctx, etag, body)` to replace them. Use the Thread ETag for replacement. For Connector Triggers, call the specific `Enable`, `Pause`, `Reconcile`, or `Retire` command.
- Decode compact Run detail and compact Run Item windows with `RunCompact`; `RunItemWindow.RunCompact` holds the compact Run. Run collections use `RunListItem` rows. `RunSummary` is the aggregate returned by `client.Runs.Summarize(ctx, params)`.
- For PATCH, set a pointer to update an optional non-nullable field and leave it `nil` to preserve the field. For nullable fields, `Some(value)` sets a value, `Null[T]()` clears it, and the zero `Opt[T]` preserves it.
- Use `FilesystemEntryKind` for file and directory listing entries. `EntryKind` now identifies inbox entry kinds.

## From 0.8

- Replace `Payload` with `Input` on request and inbox models. Cancel a Run with `client.Runs.Handle(runID).Cancel(ctx)`, which now calls `/runs/{id}/cancel`.
- Await an inbox handle with `Wait(ctx)`. On a blocked entry, inspect `InboxEntryError.Entry.BlockedByRunID` and resolve the blocking Run before waiting again.
- Build the live display from `items` snapshots and `ItemPatch`; snapshots no longer contain fold continuation. Treat `waiting` as a final display item state for deferred calls. See [Streaming and readback](streaming-and-readback.md).

## From versions before 0.8

Use `A13N_SERVICE_URL` and `A13N_API_KEY`. Replace positional client constructors with `NewClient` options, `NewPublicClient`, or `NewLoginSessionClient`. Derive login-session workspace scope with `client.WithOptions(a13n.WithWorkspace(id))`.

Replace the old generated client accessor and resource helpers with the direct resource tree. For example, use `client.Agents.Handle(id).Get(ctx)` and `client.Memories.Handle(id).Files.Handle(path).Read(ctx)`. Methods return data directly. `WithResponseInto` captures HTTP evidence when needed. Put write preconditions on the affected operation and use `WithIdempotencyKey` for stable keyed writes.

Replace the previous finite interaction flow with `AgentHandle.Run`, `Stream`, or `Submit`. Use `Chat(threadID)` for repeated turns. Run models are serializable data and do not retain a client. `RunHandle.Resume` returns a successor handle, and `Result(ctx)` observes its outcome.

Update nullable values to `Opt[T]`: default omits, `Null[T]()` sends null, and `Some(value)` sends a value. A single model type now covers each previously separate request and readback shape, including Agent configuration and Run options.
