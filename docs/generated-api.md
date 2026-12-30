# Resources and paging

Each resource lives directly on the client. Use `Handle` to bind an identifier before operating on a resource, or its children:

```go
var raw a13n.RawResponse
agent, err := client.Agents.Handle(agentID).Get(ctx, a13n.WithResponseInto(&raw))
if err != nil { return err }
agent, err = client.Agents.Handle(agentID).Update(ctx, agent.ETag(), a13n.AgentUpdate{
    Description: a13n.String("New description"),
})
```

Collections use resource-specific parameter types such as `ListAgentsParams`. Call `List(ctx, nil)` to read the default page, or call `All` to follow cursors lazily:

```go
for agent, err := range client.Agents.All(ctx, nil) {
    if err != nil { return err }
    fmt.Println(agent.ID, agent.Name)
}
```

An empty page may have a next cursor. `All` follows that cursor and rejects a repeated cursor; breaking the loop sends no more requests. The model catalog also supports a single unpaged result. Run Items use `Before` and `After` ordinals, with no cursor iterator.

A PATCH leaves omitted fields unchanged. For a nullable field, `Opt[T]` distinguishes omission, explicit `Null[T]()`, and `Some(value)`; use the JSON `omitzero` tag on your own structures. For other optional fields, a nil pointer omits the field and a non-nil pointer supplies the value, including `false`, zero, or an empty string. Public enums are named strings, so newly introduced values decode as-is. Compact and text representations are available on endpoints with view/query selectors. When `Runs.Handle(id).Get`, `InboxEntryHandle.Get`, or `Models.Catalog.List` returns an alternate shape, pass `WithResponseInto` and decode `raw.Body`; the ordinary model return is nil. Use pagination only on collection representations. Native union results also provide `As…` accessors.

Local Environment metrics use `uint64` for counters and byte totals defined with the unsigned 64-bit range. Additive fields from newer Service or Envd versions leave the typed metrics available.

Detailed Model catalog records expose `Characteristics.AudioInput.MaxAudioBytes` when supplied. This policy caps Base64-encoded bytes per inline audio file and across the whole model request. Apply the limit to the encoded audio payload, not the decoded file size.

## Secret stores and egress credentials

Call `client.SecretStores.ListTypes(ctx)` to discover supported store types and their configuration fields. Use `client.SecretStores.Handle(id).Test(ctx)` to test an existing store; `Update` and `Delete` require its current ETag.

Set either `Value` (inline) or `SecretRef` (external) on `CredentialCreate` and `CredentialRotation`. A credential read reports its `Source` and the `SecretStoreID` of an active external credential. Revoking an external credential clears `SecretStoreID` to `null`; `Source` stays `external`.

Call `client.Environments.EgressCredentials.Handle(id).Refresh(ctx)` to resolve an active external value again. The returned credential reflects the refresh; use Session readback to confirm a Session has applied that version.
