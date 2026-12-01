# Pinned Service contract

`source.json` records the upstream commit and original paths for the seven pinned inputs: OpenAPI, the Thread and Session stream schemas, and four Service semantics documents. These files are copied byte-for-byte. The SDK-local `sdk-overlay.json` selects public resource paths, callable operations, pagination and retry/CAS policy for that same commit. Generation validates the overlay against OpenAPI before emitting bindings.

To advance the snapshot, sync the Service-owned files, review an overlay for the new commit, and run `make generate` and `make check-all`. See [Contributing](../CONTRIBUTING.md) for the sync workflow.
