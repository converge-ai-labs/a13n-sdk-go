# Pinned Service contract

`source.json` records the upstream commit and original paths for the vendored OpenAPI document, SDK overlay, Thread, Session and Realtime stream schemas, display patch fixtures, and four Service semantics documents. These files are copied byte-for-byte. The Service-owned `sdk-overlay.json` selects public resource paths, callable operations, and pagination. The Go generator validates dispatch policy against the OpenAPI metadata before emitting bindings.

To advance the snapshot, sync the Service-owned files, run `make generate`, and review and validate the generated and handwritten changes with `make check-all`. See [Contributing](../CONTRIBUTING.md) for the sync workflow.
