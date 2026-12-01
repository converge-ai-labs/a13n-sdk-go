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

Use `client.Sessions.Handle(sessionID).Stream(ctx)` for all Threads in a Session. The iterator yields eight typed frame families: `thread`, `items`, `delta`, `gap`, `interactions`, `app_ready`, `schedule`, and `occurrence`. Deltas preserve raw AG-UI fields and expose the typed event after fragments are reassembled. On reconnect, Service starts a fresh snapshot; `StreamWithReconnect(ctx, n)` yields `SessionSnapshotReset` before applying it.

For saved display history, call `client.Runs.Handle(runID).Items.Get(ctx, &a13n.RunItemsParams{Before: &ordinal})`. Use the returned ordinal bounds to navigate. Detailed windows include `Run`; compact windows include `RunSummary`. `DisplayItem.TextMessage()` decodes saved text and citations.
