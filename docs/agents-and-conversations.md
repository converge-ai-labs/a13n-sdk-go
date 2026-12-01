# Agents and conversations

Bind `agent := client.Agents.Handle(agentID)` to use one Agent. A call starts a new Thread by default:

```go
run, err := agent.Run(ctx, a13n.Text("Summarize our next steps"))
```

Select a destination with `WithThread(threadID)` or `WithFork(runID)`. `WithDelivery(a13n.Delivery("next_run"))` queues input for a successor; the default is `steer`. `WithRunOptions` supplies model/runtime options. `WithNewThread` sets initial mounts, Session selection, or `MessageHistory` when creating a Thread.

Use `chat := agent.Chat(threadID)` to reuse a Thread across turns; pass an empty string to use the first submission's Thread. `chat.Run`, `chat.Stream`, and `chat.Submit` retain the Thread ID as soon as the submission is accepted. Use one Chat sequentially.

For durable submission, save the entry and Thread IDs:

```go
entry, err := agent.Submit(ctx, a13n.Text("Process this report"), a13n.WithIdempotencyKey(key))
if err != nil { return err }
threadID, entryID := entry.ThreadID(), entry.ID()
// In another process, after reconstructing the client:
run, err := client.Threads.Handle(threadID).Inbox.Handle(entryID).Wait(ctx)
```

`Wait(ctx)` binds only after the Entry is consumed. A blocked, withdrawn, or failed Entry returns `*a13n.InboxEntryError`. For a blocked Entry, inspect `err.Entry.BlockedByRunID` to find the Run that must be resolved before the queued input can proceed. `agent.Run` and `RunStream.Result` use the same rule. An incompatible steer returns an `*a13n.APIStatusError` with `Reason == "steer_incompatible"`. An exact Run is available through `client.Runs.Handle(runID)`: call `Get(ctx, nil)`, `Result(ctx)`, or `Cancel(ctx)`.
