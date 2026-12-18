# Antithesis testing of moov-io/ach

An [Antithesis](https://antithesis.com) workload for [moov-io/ach](https://github.com/moov-io/ach)
at release **v1.71.2** (the Go library for Nacha ACH files and its HTTP server), and the bugs it
found.

**Read the report: [FINDINGS.md](FINDINGS.md).** It ranks the findings by impact, with the cause in
ach's code, a suggested fix, upstream status, and the test's own false positives that were ruled
out.

**Audited 2026-12-18.** An independent review checked each finding against ach's documentation and
code, reran every repro, and accounted for every counterexample of the final Antithesis run. It
withdrew one finding (#5, documented behavior), corrected two ratings, widened three findings, and
added one (#8). The seven remaining bugs all reproduce on upstream `master` (which includes v1.71.3).
None of them is fixed upstream. #4 is a known, accepted limitation, #6 was reported in 2022 and
closed as not reproducible, and the others are not reported. See [FINDINGS.md](FINDINGS.md#audit).

| # | Finding | Impact | Upstream | Repro |
| - | --- | --- | --- | --- |
| 3 | Reads racing a batch add or delete duplicate or drop whole batches; merges also crash their handler | High | not reported | [`batch-delete-race`](repros/batch-delete-race), [`merge-segment-race`](repros/merge-segment-race) |
| 2 | Server-built files skip batch validation, so balancing a batch over $99,999,999.99 serves an offset cut short by $100,000,000 | High | not reported | [`balance-offset-overflow`](repros/balance-offset-overflow), [`contents-serves-invalid-file`](repros/contents-serves-invalid-file) |
| 1 | Re-balancing a file read from Nacha text keeps the old offset, silently ignoring a change of offset account | Medium-high | not reported | [`rebalance-keeps-old-offsets`](repros/rebalance-keeps-old-offsets) |
| 6 | `GET /files/{id}/contents` answers 200 with an empty body on any error | Medium | [#1047](https://github.com/moov-io/ach/issues/1047) (closed 2022, not fixed) | [`contents-error-200`](repros/contents-error-200) |
| 4 | Balancing deletes real entries whose receiver is named "Offset", and can store an invalid file | Low-medium | known: [#540](https://github.com/moov-io/ach/issues/540); see [#1656](https://github.com/moov-io/ach/issues/1656) | [`balance-drops-offset-named`](repros/balance-drops-offset-named), [`balance-offset-named-corrupts-file`](repros/balance-offset-named-corrupts-file) |
| 7 | Reversing a file built with the batch API fails with 500 | Low | not reported | [`reverse-after-add-batch`](repros/reverse-after-add-batch) |
| 8 | Merging changes the stored files it merges | Low | not reported | [`merge-changes-inputs`](repros/merge-changes-inputs) |
| ~~5~~ | ~~A create that answers 400 still stores the file~~ | Withdrawn: documented in `openapi.yaml` | | [`create-error-still-stores`](repros/create-error-still-stores) |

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
| [`FINDINGS.md`](FINDINGS.md) | The ranked report, with the audit |
| [`repros/`](repros) | One or more standalone repros per finding |
| [`antithesis/`](antithesis) | The workload: instrumented server image, concurrent model-checked driver, compose config, launch scripts |
| [`runs.txt`](runs.txt) | The Antithesis runs behind the report |

## The workload

A Go driver runs every server operation concurrently (create, add and delete batches, delete
files, read, merge, segment, flatten, balance, reverse) and checks each response against a model
of what the server should hold. It also checks library round trips in-process. Both the server and
the driver are instrumented with the Antithesis Go SDK. See [antithesis/README.md](antithesis/README.md).
