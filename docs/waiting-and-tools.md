# Waiting and tools

A Run with status `waiting` can require a complete batch of approvals and client tool results. Use the target `tool_call_id` as each map key:

```go
successor, err := client.Runs.Handle(runID).Resume(ctx, a13n.Answers{
    approvalID: a13n.Approve(),
    toolCallID: a13n.Returned("reviewed"),
})
if err != nil { return err }
run, err := successor.Result(ctx)
```

`Deny(reason)` records denial and `Failed(message)` records a failed tool invocation. `WithResumeInput` atomically includes additional user input. `AgentHandle.RunTools` explicitly opts into local execution: supply `Tools`, an optional `OnApproval`, `MaxRounds`, and optionally `OnStep`. Handler errors become failed tool results. If a required handler is missing, it returns the waiting Run for your application.

Retained asynchronous tools are separate from blocking Run waits. List `client.Threads.Handle(threadID).ToolExecutions` with `Active` and `Kind` filters, then call `Handle(executionID).Succeed(ctx, value)`, `.Fail(ctx, message)`, or `.Respond(ctx, response)`.

For MCP elicitation, list `client.Runs.Handle(runID).MCPInputs`, then call `Handle(requestID).Accept(ctx, content)`, `.Decline(ctx)`, or `.Cancel(ctx)`.
