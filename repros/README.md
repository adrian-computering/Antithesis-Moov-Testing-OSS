# Repros for moov-io/ach v1.71.2 findings

Each directory is one finding. Start an ach server at the release, then run a repro against it:

```sh
git clone --branch v1.71.2 https://github.com/moov-io/ach && cd ach
go run ./cmd/server -http.addr :8080 -admin.addr :9090 &

cd <this directory>
ACH_URL=http://localhost:8080 go run ./rebalance-keeps-old-offsets
```

Each prints `OK` for behavior that holds and `BUG` for behavior that breaks the guarantee.

| Repro | Finding |
| --- | --- |
| `rebalance-keeps-old-offsets` | Re-balancing a Nacha-uploaded file keeps its old offsets and adds new ones |
| `balance-offset-overflow` | Balancing a batch over $99,999,999.99 stores an offset that is served with its leading digit cut off |
| `batch-delete-race` | Reads during a batch delete return an untouched batch twice, or drop one (timing dependent; ~1 in 100 reads) |
| `balance-drops-offset-named` | Balancing deletes real entries whose receiver is named "Offset" |
| `create-error-still-stores` | A create that answers 400 still stores the file |
| `contents-error-200` | `GET /files/{id}/contents` answers 200 with an empty body on errors, including a missing file |
| `reverse-after-add-batch` | Reversing a file built with `POST /files/{id}/batches` fails with 500 |
