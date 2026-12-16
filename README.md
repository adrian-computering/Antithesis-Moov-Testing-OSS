# Antithesis testing of moov-io/ach

An [Antithesis](https://antithesis.com) workload for [moov-io/ach](https://github.com/moov-io/ach)
at its latest release, **v1.71.2** (the Go library for Nacha ACH files and its HTTP server), and
the bugs it found.

**Read the report: [FINDINGS.md](FINDINGS.md).** It ranks 7 confirmed bugs by impact, with the
cause in ach's code, a suggested fix, and the test's own false positives that were ruled out.

| # | Finding | Impact | Repro |
| - | --- | --- | --- |
| 1 | Re-balancing a Nacha-uploaded file keeps old offsets and adds new ones | High | [`rebalance-keeps-old-offsets`](repros/rebalance-keeps-old-offsets) |
| 2 | Balancing a batch over $99,999,999.99 serves an offset cut short by $100,000,000 | High | [`balance-offset-overflow`](repros/balance-offset-overflow) |
| 3 | Reads racing a batch delete duplicate or drop whole batches | High | [`batch-delete-race`](repros/batch-delete-race) |
| 4 | Balancing deletes real entries whose receiver is named "Offset" | High | [`balance-drops-offset-named`](repros/balance-drops-offset-named) |
| 5 | A create that answers 400 still stores the file | Medium | [`create-error-still-stores`](repros/create-error-still-stores) |
| 6 | `GET /files/{id}/contents` answers 200 with an empty body on any error | Medium | [`contents-error-200`](repros/contents-error-200) |
| 7 | Reversing a file built with the batch API fails with 500 | Low | [`reverse-after-add-batch`](repros/reverse-after-add-batch) |

## Reproduce a finding

Each repro is a standalone Go program that runs against a stock ach server; no Antithesis needed.

```sh
git clone --branch v1.71.2 https://github.com/moov-io/ach && cd ach
go run ./cmd/server -http.addr :8080 -admin.addr :9090 &

cd <this repo>/repros
ACH_URL=http://localhost:8080 go run ./rebalance-keeps-old-offsets
```

Each prints `OK` for behavior that holds and `BUG` for behavior that breaks the guarantee. See
[repros/README.md](repros/README.md).

## Layout

| Path | Contents |
| --- | --- |
| [`FINDINGS.md`](FINDINGS.md) | The ranked report |
| [`repros/`](repros) | One standalone repro per finding |
| [`antithesis/`](antithesis) | The workload: instrumented server image, concurrent model-checked driver, compose config, launch scripts |
| [`runs.txt`](runs.txt) | The Antithesis runs behind the report |

## The workload

A Go driver runs every server operation concurrently (create, add and delete batches, delete
files, read, merge, segment, flatten, balance, reverse) and checks each response against a model
of what the server should hold. It also checks library round trips in-process. Both the server and
the driver are instrumented with the Antithesis Go SDK. See [antithesis/README.md](antithesis/README.md).
