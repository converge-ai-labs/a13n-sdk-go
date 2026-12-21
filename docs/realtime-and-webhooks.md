# Realtime and webhooks

Use `client.Realtime.Availability(ctx, params)` to check model support. Create a realtime Session and redeem its short-lived ticket with `client.Realtime.Connect(ctx, ticket)`. The SDK handles the WebSocket subprotocol. Wait for `RealtimeReady` before sending media or text.

Call `socket.SendPCM(ctx, pcm16le)` for microphone samples and `socket.Receive(ctx)` for PCM16LE playback and typed JSON frames. Track the playback offset to report the device playhead through `socket.Interrupt(ctx, playedBytes)`. Call `socket.Stop(ctx)` to hang up; if you miss the seal frame, use `socket.Result(ctx)` to read the exact Run over HTTP.

For `RealtimeDesktopOverlay`, read `frame.DesktopOverlay.Snapshot`. Each item’s `ValueByDiscriminator()` returns an `OverlayPoint`, `OverlayLabel`, `OverlayShape` for `box` and `ellipse`, or `OverlayArrow`. Treat each snapshot as a replacement; a snapshot with no items clears existing annotations. `Target`, `VirtualCursor`, and `TTLMs` are pointers so a missing value is distinct from a value such as a zero TTL. On Session and Thread SSE streams, the same transient snapshot arrives in the `a13n.desktop.overlay` custom event under `Value.event.payload`.

Verify signed Service deliveries with the independent `github.com/converge-ai-labs/a13n-sdk-go/webhooks` package:

```go
body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 1<<20))
if err != nil { return err }
event, err := webhooks.Unwrap(body, req.Header, signingSecret)
```

Verification uses the original body and a five-minute timestamp window, and checks the signed envelope ID against `webhook-id`. Use `event.DeliveryID` as your persistent deduplication key. The envelope retains the raw authenticated JSON for both known and future event types.

For `schedule_occurrence.*` events, read `event.Occurrence` for the occurrence status and scheduling details. A completed occurrence can include `CompletedAt`, `CompletionRunID`, and `ExecutionOutcome`. For `webhooks.TypeBudgetWarning` and `webhooks.TypeBudgetExceeded`, read `event.Budget` for the policy and `event.Alert` for the period, threshold, and decimal-string amounts.
