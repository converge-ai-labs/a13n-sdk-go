# Realtime and webhooks

Use `client.Realtime.Availability(ctx, params)` to check model support. Create a realtime Session and redeem its short-lived ticket with `client.Realtime.Connect(ctx, ticket)`. The SDK handles the WebSocket subprotocol. Wait for `RealtimeReady` before sending media or text.

Call `socket.SendPCM(ctx, pcm16le)` for microphone samples and `socket.Receive(ctx)` for PCM16LE playback and typed JSON frames. Track the playback offset to report the device playhead through `socket.Interrupt(ctx, playedBytes)`. Call `socket.Stop(ctx)` to hang up; if you miss the seal frame, use `socket.Result(ctx)` to read the exact Run over HTTP.

Verify signed Service deliveries with the independent `github.com/converge-ai-labs/a13n-sdk-go/webhooks` package:

```go
body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 1<<20))
if err != nil { return err }
event, err := webhooks.Unwrap(body, req.Header, signingSecret)
```

Verification uses the original body and a five-minute timestamp window. Use `event.DeliveryID` as your persistent deduplication key. Typed payloads carry Run, attempt, Schedule, or Occurrence data; the envelope retains the raw authenticated JSON as well.
