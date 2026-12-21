# Streaming and readback

Use `agent.Stream` for live text or AG-UI events. Close it on every exit:

```go
stream, err := agent.Stream(ctx, a13n.Text("Write two sentences"))
if err != nil { return err }
defer stream.Close()
for chunk, err := range stream.TextStream() {
    if err != nil { break } // Result can still retrieve the sealed output.
    fmt.Print(chunk)
}
run, err := stream.Result(ctx)
```

Text chunks preview only root assistant messages. A quickly sealed Run with no observed chunks can yield its completed string once. `Events` exposes the same stream's frames with typed AG-UI events, including citation annotations. Choose one iterator. After a gap or reset, read authoritative output from `Result(ctx)` rather than continuing to append provisional text.

Use `client.Sessions.Handle(sessionID).Stream(ctx)` for all Threads in a Session. The iterator yields eight typed frame families: `thread`, `items`, `delta`, `gap`, `interactions`, `app_ready`, `schedule`, and `occurrence`. Deltas preserve raw AG-UI fields and expose the typed event after fragments are reassembled. An `occurrence` frame can carry a new nonempty string status; your application can handle it without interrupting the stream. Missing, empty, or non-string statuses yield `ErrProtocol`. On reconnect, Service starts a fresh snapshot; `StreamWithReconnect(ctx, n)` yields `SessionSnapshotReset` before applying it.

Maintain a display map per Run. On `SessionItemsFrame`, remove items with ordinal at or above `First` and insert the supplied `Items`. On `SessionDeltaFrame`, apply `delta.Item` against that map:

```go
changed, err := a13n.ApplyItemPatch(items, delta.Item)
if err != nil { return err } // Reload the authoritative items if the base is missing.
for _, item := range changed {
    items[item.ID] = item
}
```

The helper leaves the input map unchanged. Thread deltas expose the same `ItemPatch`; use the Thread cursor for delivery and reload saved items on a gap. On a Session `gap`, use the next `items` frame as the new base. After `SessionSnapshotReset`, discard the unfinished displays from the old connection. A patch does not append text to a truncated preview with a content reference; use a later snapshot or read the full field. Items for deferred calls can be `waiting`, including in a sealed Run.

For saved display history, call `client.Runs.Handle(runID).Items.Get(ctx, &a13n.RunItemsParams{Before: &ordinal})`. Use the returned ordinal bounds to navigate. Detailed windows include `Run`; compact windows include `RunCompact`. `DisplayItem.TextMessage()` decodes saved text and citations.
