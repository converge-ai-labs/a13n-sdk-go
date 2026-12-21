# Go SDK application guide

Start with the [quickstart](../README.md), then choose a guide:

- [Authentication](authentication.md): API keys, public clients, cookie login, workspace scope, and custom TLS.
- [Agents and conversations](agents-and-conversations.md): Run, Stream, Submit, and multi-turn Chat.
- [Streaming and readback](streaming-and-readback.md): text previews, Session snapshots, and saved ordinal windows.
- [Waiting and tools](waiting-and-tools.md): blocking approvals, client tools, retained external tools, and MCP input.
- [Files and Memory](files-and-memory.md): Assets, multipart uploads, and Memory file ETags.
- [Periodic budgets](budgets.md): create limits, update with `If-Match`, and reset period usage.
- [Desktop control and tool discovery](desktop-and-tool-discovery.md): MCP and Connection prefix migration, discovery groups, and desktop control.
- [Resources and paging](generated-api.md): collection names, cursor iteration, and raw evidence.
- [Errors and recovery](errors-and-recovery.md): context cancellation, safe retry, and unknown write outcomes.
- [Realtime and webhooks](realtime-and-webhooks.md): realtime PCM, desktop overlays, and signed lifecycle events.
- [Migration to `v1.0.0`](execution-and-migration.md): update webhook Occurrences, Envd metrics, and legacy resource calls.

Examples assume the root package is imported as `a13n`, and a client and caller `context.Context` are available. The [Go SDK contract](../spec/README.md) documents lifecycle and transport behavior.
