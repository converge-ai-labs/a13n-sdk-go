# Assets and Memory files

Upload a file and pass the resulting Asset directly into an Agent input:

```go
asset, err := client.Assets.Upload(ctx, a13n.UploadFile{
    Filename: "notes.md",
    Body: strings.NewReader(markdown),
}, a13n.WithIdempotencyKey(uploadKey))
if err != nil { return err }
run, err := agent.Run(ctx, a13n.Input{a13n.TextPart("Summarize this"), asset})
```

The SDK infers common MIME types from a built-in table. Set `ContentType` explicitly to override it. It applies the `:upload` subkey to the multipart request. The Asset creation request reuses the upload ID and filename as its Service-owned idempotency identity. Bytes and strings readers support replay; an arbitrary stream is sent once. Use the same logical key and bytes to reconcile an interrupted upload. `AssetUploadError` also exposes the completed upload ID if Asset creation fails.

Memory file handles use a relative path. The file ETag uses the file ID and current version:

```go
file := client.Memories.Handle(memoryID).Files.Handle("notes/a.md")
current, err := file.Read(ctx)
if err != nil { return err }
err = file.Delete(ctx, current.ETag())
```

For Mount and Inbox edits, use the owning Thread's ETag. Organization App Plugin edits use the Organization ETag, and Connector Webhook configuration uses the Provider ETag.
