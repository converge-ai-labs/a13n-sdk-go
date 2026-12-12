# Go SDK contract

Service owns authorization, durable state, execution, and wire semantics. This module projects the checked [`sdk-overlay.json`](../contract/sdk-overlay.json) on the pinned Service HTTP contract; the 462 operation identities resolve to 458 callable operations and four protocol ingress exclusions. `internal/wire` contains oapi-codegen schemas and request builders. Public resources bind IDs locally and make requests only through context-bearing methods.

Ordinary operations return typed data; `WithResponseInto` records HTTP evidence. `Opt[T]` distinguishes omission, explicit null, and a supplied value. Open string enums preserve new values. Versioned resources calculate a strong ETag from ID and version, using Model key for Model and file ID for Memory file. Inbox and mounts use the owning Thread ETag, Organization App Plugins use Organization, Connector Webhook configuration uses Provider, and desktop takeover and handback use desktop control state. Mandatory conditional writes require the ETag argument. A Memory restore may take a conditional `WithIfMatch`.

Authentication uses either a key, a public client, or a cookie jar with CSRF. Setting an explicit Service URL cannot select an environment key. Workspace scope applies to cookie-authenticated business operations. Derived clients share the effective HTTP client, cookies, and CSRF state. HTTP redirects are disabled. SDK logging records operation names, attempts, and statuses only.

Agent Run, Stream, and Submit share durable inbox submission. An inbox wait binds to a Run only after consumption. A non-null `blocked_by_run_id` ends the wait with `InboxEntryError` from the same entry read. A sealed Run is data, including waiting, failed, or cancelled states. Blocking Resume returns the successor Run identity; retained external responses and durable MCP elicitation use separate resources.

Stream text is provisional; an exact Run result is authoritative. Closing a stream releases local observation without requesting remote cancellation. Session reconnect creates a fresh snapshot and signals reset. Session and Thread deltas carry `ItemPatch`; `ApplyItemPatch` derives changed items from the supplied display baseline without updating it.

Cursor iterators continue through empty pages while a next cursor exists, stop on repeated cursors, and read no additional page after the consumer stops. Run Items use ordinal windows. Retries are limited to operations authorized by the pinned HTTP contract, replayable bodies, and non-CAS requests; keyed retries preserve the logical key and bytes. Callers reconcile unknown writes with the original key and payload or an authoritative read.

The companion `webhooks` package verifies raw signed deliveries using the standard library. Lifecycle delivery is at least once; callers deduplicate by delivery ID. Realtime uses the issued ticket as a WebSocket subprotocol credential and the exact Run ID for HTTP seal recovery.
