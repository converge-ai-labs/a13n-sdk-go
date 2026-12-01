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
run, err := client.Threads.Handle(threadID).Inbox.Handle(entryID).Result(ctx)
```

`Result(ctx)` binds only after the Entry is consumed. A withdrawn or failed Entry returns `*a13n.InboxEntryError` even when it was assigned a Run ID. An exact Run is available through `client.Runs.Handle(runID)`: call `Get(ctx, nil)`, `Result(ctx)`, or `Cancel(ctx)`.
