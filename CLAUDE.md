# cage

## Versioning

For now, a release is a patch release unless it raises the state store's form (`schemaVersion` in [internal/state/store.go](internal/state/store.go)).

- A pull request that raises `schemaVersion` gets the `minor` label. The release then says that the store changes form: every part has to be restarted with the new cage.
- Every other pull request gets no `minor` or `major` label, new features included. Its kind label (`feature`, `bugfix`) stays.
- Before you add `minor` to a pull request, check that it changes `schemaVersion`.
