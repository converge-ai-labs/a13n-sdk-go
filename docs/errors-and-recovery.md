# Errors and recovery

Use `errors.Is` for HTTP families and `errors.As` for actionable details:

```go
var status *a13n.APIStatusError
switch {
case errors.Is(err, a13n.ErrPreconditionFailed):
    // Read the current resource, apply the intended change, and compare again.
case errors.As(err, &status):
    log.Printf("service error %s (request %s)", status.Code, status.RequestID)
}
```

An `APIStatusError` exposes the status, code, message, request ID, details, and `details.reason`. For a 400 `invalid_argument` response, `status.FieldIssues()` reads `details.fields` as field/reason pairs. A 422 `invalid_skill_policy` matches `ErrUnprocessableEntity`; use `a13n.ErrorCode(status.Code) == a13n.ErrorCodeInvalidSkillPolicy` to distinguish it from other 422 responses. Pass `WithResponseInto(&raw)` for response headers, HTTP status, request ID, and a buffered success body. The target belongs to one call at a time.

The client retries up to twice by default: bounded safe reads, verified repeatable POST commands, and keyed POSTs with replayable bodies. If `Retry-After` exceeds 60 seconds or the caller's remaining time, the client returns the HTTP error without retrying. It never automatically retries an `If-Match` write or a non-replayable body. Set `WithMaxRetries(0)` to disable SDK retries.

When a write is dispatched but its outcome is unknown, `*a13n.UnknownOutcomeError` carries the operation, key when applicable, and available HTTP evidence. Persist the request body and `WithIdempotencyKey(key)` before dispatch when recovery matters. Replay a keyed operation with the same key and body; for other writes, read the authoritative resource before retrying. A context cancellation closes local I/O. Use `RunHandle.Cancel(ctx)` to request remote cancellation.
