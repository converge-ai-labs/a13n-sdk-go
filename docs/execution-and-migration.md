# Migrate to Go SDK 0.8.0

Use `A13N_SERVICE_URL` and `A13N_API_KEY`. Replace positional client constructors with `NewClient` options, `NewPublicClient`, or `NewLoginSessionClient`. Derive login-session workspace scope with `client.WithOptions(a13n.WithWorkspace(id))`.

Replace the old generated client accessor and resource helpers with the direct resource tree. For example, use `client.Agents.Handle(id).Get(ctx)` and `client.Memories.Handle(id).Files.Handle(path).Read(ctx)`. Methods return data directly. `WithResponseInto` captures HTTP evidence when needed. Put write preconditions on the affected operation and use `WithIdempotencyKey` for stable keyed writes.

Replace the previous finite interaction flow with `AgentHandle.Run`, `Stream`, or `Submit`. Use `Chat(threadID)` for repeated turns. Run models are serializable data and do not retain a client. `RunHandle.Resume` returns a successor handle, and `Result(ctx)` observes its outcome.

Update nullable values to `Opt[T]`: default omits, `Null[T]()` sends null, and `Some(value)` sends a value. A single model type now covers each previously separate request and readback shape, including Agent configuration and Run options.
