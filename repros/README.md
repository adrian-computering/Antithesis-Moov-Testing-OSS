# Repros for moov-io/ach v1.71.2 findings

Each directory reproduces one finding. Start an ach server at the release, then run a repro
against it:

```sh
git clone --branch v1.71.2 https://github.com/moov-io/ach && cd ach
go run ./cmd/server -http.addr :8080 -admin.addr :9090 &

cd <this directory>
ACH_URL=http://localhost:8080 go run ./rebalance-keeps-old-offsets
```

Each prints `OK` for behavior that holds and `BUG` for behavior that breaks the guarantee. Every
repro below was rerun on 2026-12-18 against v1.71.2 and against a server built from upstream
`master` (which includes v1.71.3), and gives the same result on both.

| Repro | Finding |
| --- | --- |
| `batch-delete-race` | #3: flatten, contents and JSON reads during a batch delete return an untouched batch twice, or drop one (timing dependent; usually within a few dozen reads) |
| `merge-segment-race` | #3: the same for `segment` (within a few dozen reads) and `merge` (rare wrong files, frequent closed connections from a crashed handler). Pass `segment` or `merge` |
| `balance-offset-overflow` | #2: balancing a batch over $99,999,999.99 stores an offset that is served with its leading digit cut off |
| `contents-serves-invalid-file` | #2: `GET /files/{id}/contents` serves, as 200, a file that `GET /files/{id}/validate` rejects |
| `rebalance-keeps-old-offsets` | #1: re-balancing a file read from Nacha text keeps its old offset and adds new ones |
| `contents-error-200` | #6: `GET /files/{id}/contents` answers 200 with an empty body on errors, including a missing file |
| `balance-drops-offset-named` | #4: balancing deletes real entries whose receiver is named "Offset" |
| `balance-offset-named-corrupts-file` | #4: the same deletion can store a balanced file with a wrong batch control or an empty batch, which then can't be reversed |
| `reverse-after-add-batch` | #7: reversing a file built with `POST /files/{id}/batches` fails with 500 |
| `merge-changes-inputs` | #8: `POST /merge` changes the stored files it merges |
| `create-error-still-stores` | #5, **withdrawn**: a create that answers 400 still stores the file. `openapi.yaml` documents this, so its `BUG` lines show the documented behavior, not a bug |
