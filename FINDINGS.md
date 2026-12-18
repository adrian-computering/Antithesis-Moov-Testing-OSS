# moov-io/ach v1.71.2: findings

Target: [moov-io/ach](https://github.com/moov-io/ach) at release **v1.71.2**: the Go library for
Nacha ACH files and its HTTP server (`cmd/server`).

Method: an Antithesis workload (`antithesis/ach`) drives an instrumented ach server with a
concurrent, model-checked Go driver, and checks the library in-process. Each finding below was
confirmed in ach's own code and reproduced outside Antithesis with a standalone program in
`repros/`, against a stock `go run ./cmd/server`. Each was checked to be a bug in ach, not in the
test: false positives the test produced along the way are listed at the end.

**Audited 2026-12-18** (see [Audit](#audit) for the method). An independent review checked every
finding against ach's documentation and code, reran every repro, and accounted for every
counterexample of the final Antithesis run. The audit **withdraws #5**, which is documented
behavior; corrects the impact of #1 and the rating of #4; widens the scope of #2, #3 and #4; and
adds #8. Every remaining finding still reproduces on upstream `master` (`cf750ff`, which includes
v1.71.3).

Ranked by significance: silently wrong money first, then misleading API behavior, then loud
failures.

| # | Finding | Impact | Trigger | Upstream | Repro |
| - | --- | --- | --- | --- | --- |
| 3 | Reads racing a batch add or delete duplicate or drop whole batches; merges also crash their handler | **High**: a downloaded, merged or derived file pays a batch twice or skips one, with control totals recomputed to match | concurrent requests on one file | not reported; not fixed | `batch-delete-race`, `merge-segment-race` |
| 2 | Server-built files skip batch and entry validation, so balancing a batch over $99,999,999.99 serves an offset cut short by $100,000,000 | **High**: a 200-OK Nacha file with a wrong amount (its control totals give it away) | deterministic | not reported; leak came with [#1722](https://github.com/moov-io/ach/pull/1722); not fixed | `balance-offset-overflow`, `contents-serves-invalid-file` |
| 1 | Re-balancing a file read from Nacha text keeps the old offset and adds new ones | **Medium-high**: a change of offset account is silently ignored, in a file that validates | deterministic | not reported; not fixed | `rebalance-keeps-old-offsets` |
| 6 | `GET /files/{id}/contents` answers 200 with an empty body on any error | Medium: clients treat failures, even a missing file, as success | deterministic | reported as [#1047](https://github.com/moov-io/ach/issues/1047) (2022), closed as not reproducible; not fixed | `contents-error-200` |
| 4 | Balancing deletes real entries whose receiver is named "Offset", and can store an invalid file | Low-medium: a payment disappears, but only for an exact, unpadded name | deterministic, name-dependent | known: [#540](https://github.com/moov-io/ach/issues/540) (closed 2022, no change); addenda count part overlaps open [#1656](https://github.com/moov-io/ach/issues/1656) / [#1657](https://github.com/moov-io/ach/pull/1657) | `balance-drops-offset-named`, `balance-offset-named-corrupts-file` |
| 7 | Reversing a file built with the batch API fails with 500 | Low: loud failure with a workaround | deterministic | not reported; not fixed | `reverse-after-add-batch` |
| 8 | Merging changes the stored files it merges | Low: today only line numbers change, but stored files share entries with merge output | deterministic | not reported; same class as [#1722](https://github.com/moov-io/ach/pull/1722) and [#2035](https://github.com/moov-io/ach/pull/2035); not fixed | `merge-changes-inputs` |
| ~~5~~ | ~~A create that answers 400 still stores the file~~ | **Withdrawn**: documented behavior | | `openapi.yaml` | `create-error-still-stores` |

---

## 1. Re-balancing a file read from Nacha text keeps the old offset and adds new ones

**What happens.** `POST /files/{id}/balance` (and `Batch.WithOffset` + `Create` in the library) is
meant to *replace* a batch's offset records: `upsertOffsets` first removes "any Offset records
already on the batch", then adds new ones (`docs/balanced-offset.md`: "On each batch.Create() call
the offset record will be re-tabulated"). For a file read from Nacha text, the removal matches
nothing, so the old offsets stay and new ones are added on top.

From the repro: a file paying JANE DOE $1.00, balanced against account `OLD`, uploaded as Nacha,
then re-balanced against `NEW`:

```
uploaded   code=22 amount=100 name="JANE DOE" account="12345"
uploaded   code=27 amount=100 name="OFFSET"   account="OLD"
rebalanced code=22 amount=100 name="JANE DOE" account="12345"
rebalanced code=27 amount=100 name="OFFSET"   account="OLD"    <- should have been removed
rebalanced code=27 amount=100 name="OFFSET"   account="NEW"
rebalanced code=22 amount=100 name="OFFSET"   account="NEW"    <- offsets the stale offset
BUG     re-balancing replaces the offset: 3 offset records, want 1
BUG     file debits total $1.00: got 200
```

The batch still nets to zero, so the file validates and looks balanced. The old offset account is
still debited $1.00, and the new account gets a matching debit and credit (a wash), so **the
requested change of offset account is silently ignored**. The file also carries spurious entries
and doubled gross totals. The `WithOffset` doc comment says the debit and credit offsets are
"mutually exclusive"; this file has both.

**Cause.** `batch.go:1358`, `strings.EqualFold(b.Entries[i].IndividualName, offsetIndividualName)`,
compares the raw field. The Nacha reader keeps the field's padding (`entryDetail.go:238`,
`ed.IndividualName = record[54:76]` gives `"OFFSET                "`), so the comparison fails for
every file that came from Nacha text: uploads, `GET .../contents` round trips, and reversals.
Files built in memory (or from JSON written by ach) have the unpadded name and work.

**Fix.** Identify offsets by more than the name. See #4: comparing `strings.TrimSpace(IndividualName)`
alone would extend #4 to every file read from Nacha text.

**Found by** property `balancing keeps every entry exactly once` (an offset the model had seen
removed was returned again), in local runs and every Antithesis run.

**Audit.** Confirmed over HTTP and in the library alone (read a balanced Nacha file, `WithOffset`,
`Create`). The same file built in memory re-balances correctly to one offset. The original report
said the file "moves money twice" and "charges both accounts"; the new account nets to zero, so
the harm is the ignored account change. In the final run, 91 counterexamples of
`balancing keeps every entry exactly once` are this bug.

## 2. Server-built files skip batch and entry validation; an offset over $99,999,999.99 is served truncated

**What happens.** An entry's amount field holds 10 digits, so no entry can exceed $99,999,999.99
(`NachaEntryAmountLimit`). Balancing a batch whose credits (or debits) add up to more creates an
offset entry that can't be written. The server doesn't reject it: `POST /files/{id}/balance`
answers 200 and stores the file, and `GET /files/{id}/contents` serves it with the offset's
leading digit cut off, while the batch and file controls keep the full total. From the repro,
two valid credits of $60,000,000.00:

```
BUG     balancing is rejected, since the $120,000,000.00 offset can't be one entry: 200 {"id":"dfacb8...","error":null}
        offset record: 627231380104999              2000000000               OFFSET                OF0231380100000003
        batch control: 820000000300473465860120000000000120000000001234567890 ...
BUG     the served Nacha file parses: ... TotalDebitEntryDollarAmount calculated 2000000000 is out-of-balance with batch control 12000000000
```

The offset debits $20,000,000.00 instead of $120,000,000.00. A receiver that checks control totals
rejects the file; one that doesn't moves the wrong amount.

**The validation gap is wider than balancing.** Every file the server builds from a stored file
skips batch and entry validation. The create API stores files that fail validation (documented in
`openapi.yaml`), and `GET /files/{id}/contents` then serves such a file as `200`, which the spec
defines as "File built successfully without errors", while `GET /files/{id}/validate` rejects it
(`contents-serves-invalid-file`):

```
        validate: 400 error=invalid ACH file: Amount 0 this batch type requires that the amount is non-zero
BUG     contents of a file that fails validation is refused: 200, 950 bytes
BUG     served contents pass the library's default validation: line:4 ... Amount 0 this batch type requires that the amount is non-zero
```

**Cause.** Two defects combine:

- `cloneFile` (`server/service.go:408`), used by every operation on a stored file, parses the file
  with `ValidateOpts{SkipAll: true}` and then restores the original options with
  `File.SetValidation`. That sets the file and its header only (`file.go:958`), so **every cloned
  batch keeps `SkipAll`**: `Batch.Create()` after `WithOffset` doesn't validate, and the writer's
  `file.Validate()` skips batch and entry checks. (The library alone does catch it:
  `Batch.Create()` on an uncloned batch returns `Amount 12000000000 does not match formatted value 2000000000`.)
  This `cloneFile` arrived in `7d8776b` ([#1722](https://github.com/moov-io/ach/pull/1722),
  2025-12-25), which fixed service methods mutating stored files.
- `EntryDetail.AmountField()` (`entryDetail.go:446`) formats with `numericField(ed.Amount, 10)`,
  which keeps the last 10 digits instead of failing.

**Fix.** Make `File.SetValidation` (or `cloneFile`) reset batch options too. Split an offset larger
than the field limit into several offset entries, or reject the balance. Make the writer refuse an
amount that overflows its field.

**Found by** the final Antithesis run: 15 counterexamples of `served file contents parse as a valid
Nacha file`, each with a batch control exactly 10^10 cents above its entries. The workload draws
1 in 10 amounts from $1,000,000 to $99,999,999.99, so batches of a few large entries cross the limit.

**Audit.** Confirmed. Running the exact `cloneFile` steps in the library shows the batch skipping
validation and the writer emitting `2000000000`. Upstream treats the same symptom, a truncated
amount next to a full control total, as a corruption bug: it fixed it for IAT and ADV entries in
[#1928](https://github.com/moov-io/ach/pull/1928) by relying on validation, which this leak
bypasses.

## 3. Reads racing a batch add or delete duplicate or drop whole batches

**What happens.** While a batch is added to or deleted from a stored file, a concurrent read of
the same file (`GET /files/{id}`, `/contents`, and every operation built on a read: `/flatten`,
`/segment`, `/balance`, `/reverse`, `/merge`) can return a different, untouched batch twice, or
leave one out. From the repro (a file of 30 batches; a writer deletes the first batch and appends a
new one; readers check every batch stored before the read and not deleted until after it):

```
BUG     flatten  read #195: batches no one touched during the read: [b46 returned 2 times b27 returned 0 times]
BUG     flatten  read #223: batches no one touched during the read: [b50 returned 2 times b25 returned 0 times]
BUG     json     read #474: batches no one touched during the read: [b78 returned 2 times]
```

A duplicated batch in a downloaded or merged file pays every entry in it twice; a dropped batch
skips payments, and the file's control totals are recomputed to match, so nothing downstream
notices. Derived files (balanced, flattened, segmented, merged) are stored with the damage.

`POST /merge` is the worst path. It rarely returns a wrong file (a few in 10,000 merges on a
laptop, and only missing batches), but the merge itself often crashes its request handler with
`runtime error: index out of range [30] with length 30` in `ach.(*outFile).add` (`merge.go:501`).
`net/http` recovers the panic, so the server stays up, but the client's connection is closed with
no response: 895 of 31,344 merges in one `merge-segment-race merge` run.

**Cause.** The in-memory repository returns its own `*ach.File` (`server/repository.go:90`,
`FindFile`), and every handler reads `file.Batches` after the repository lock is released.
`DeleteBatch` (`server/repository.go:189`) removes a batch in place,
`file.Batches = append(file.Batches[:i], file.Batches[i+1:]...)`, under the lock, which shifts
the shared backing array under any reader walking it: the reader sees the next batch twice and
misses the one it skipped. `StoreBatch` appends under the lock while readers walk without it.
Most handlers at least copy the file (`cloneFile`) right after the lock is released, but
`MergeFiles` (`server/service.go:341`) passes the repository's objects straight to
`ach.MergeFiles` and works on them for the whole merge. It is a Go data race. With the server
built with `-race`, the repro fails within a few reads and the detector reports dozens of races,
such as:

```
Write at 0x00c0003f2338 by goroutine 27:
  ach.(*File).AddBatch()                     file.go:896
  server.(*repositoryInMemory).StoreBatch()  server/repository.go:137
Previous read at 0x00c0003f2338 by goroutine 32:
  ach.(*File).MarshalJSON()                  file.go:227
  server.encodeResponse()                    server/routing.go:319
```

and the same for `DeleteBatch` (`server/repository.go:189`).

**Fix.** Copy on write in the repository (build a new slice in `DeleteBatch`/`StoreBatch` and store
it), or return a deep copy from `FindFile` while holding the read lock, as `cloneFile` already does
but too late. Copy the files in `MergeFiles` too (see #8).

**Found by** Antithesis: `a stored file holds exactly the entries written to it`,
`a stored batch is served as one batch`, `flattening/segmenting/merging keeps every entry exactly once`,
each mostly passing with rare failures, the signature of a race.

**Audit.** Confirmed. The original repro failed on every attempt, usually within 6 to 50 reads
rather than the "about once per hundred reads" first reported; a `-race` server reported 30 races
in one run. In the final Antithesis run, every one of the 45 counterexamples of
`a stored file holds exactly the entries written to it` overlapped a batch add or delete on the
same file, and 38 contain a duplicated entry, which no serial order of operations allows. The
original repro didn't cover segment or merge, which the run also failed; `merge-segment-race` does,
and found the handler crashes. The workload treats a closed connection as an unknown outcome and
moves on, so the Antithesis run couldn't see them.

## 4. Balancing deletes real entries whose receiver is named "Offset"

**What happens.** `upsertOffsets` treats every entry whose `IndividualName` equals "OFFSET" in any
case as an earlier offset record and deletes it. A real receiver of that name (for CCD batches the
field is the receiving *company* name) is removed from the file, and the new offset is computed
without it. From the repro, a batch paying JANE DOE $100 and "Offset" $250:

```
entry E1  code=22 amount=10000 name="JANE DOE"
entry     code=27 amount=10000 name="OFFSET"
BUG     the $250 credit to the receiver named Offset survives balancing
BUG     the offset debit covers both credits: got 10000, want 35000
```

**It can also store an invalid file** (`balance-offset-named-corrupts-file`), and the balance still
answers 200 because of #2's validation gap:

- If the deleted entry has an addenda record, `upsertOffsets` lowers the batch's
  `EntryAddendaCount` by 1 (`batch.go:1366`), not by 1 plus its addenda, so the stored batch
  control is too high: `EntryAddendaCount calculated 2 is out-of-balance with batch control 3`.
- If it was the batch's only entry, the stored file has an empty batch, and reversing it fails with
  `entries must have Entry Record(s) to be built`.

**Cause.** `batch.go:1358`; the code's own TODO there points at
[#540](https://github.com/moov-io/ach/issues/540), in which the maintainers asked whether the
name heuristic was good enough and closed the issue in 2022 without changing it.

**Fix.** Mark offsets the library created (for example a flag on `EntryDetail`, or the offset's
account and routing number from `Batch.offset`) instead of matching on a free-text name. That also
fixes #1. The open [#1657](https://github.com/moov-io/ach/pull/1657) corrects the addenda count,
but by copying the deleted entry's addenda onto the new offset, which for a real receiver named
"Offset" would move their remittance information onto the bank's offset.

**Found by** the workload's generator, which names 2% of receivers "Offset"; property
`balancing keeps every entry exactly once`.

**Audit.** Confirmed, but rated down from High. The heuristic is known and accepted upstream, and it
fires only on an exact, unpadded name, so only for files created from JSON or in memory: because of
#1, a receiver named "Offset" in a file read from Nacha text is *not* deleted today. The
generator's 2% "Offset" names make it look more common than it is. In the final run, 65
counterexamples of `balancing keeps every entry exactly once` are this bug, and so are the 10
counterexamples of `reversing a stored file succeeds` on derived files, which were first put down
to torn reads (#3).

## ~~5. A create that answers 400 still stores the file~~ (withdrawn)

**Withdrawn by the audit: this is documented behavior.** `openapi.yaml` says, for
`POST /files/create`: *"The service stores a File that fails validation, and the 400 response has
the File ID so the File can be fixed with other calls. If a File with the same ID exists, the
service does not store the new File and the 400 response has the `error` `already exists`."* The
`POST /files/{fileID}` and `/files/{fileID}/new` responses say the same. Every behavior below is
what the API promises.

The original report, kept for reference: `POST /files/{id}` with a file that fails validation
answers 400 with the validation error and stores the half-parsed file; a retry gets
`already exists`.

```
OK      create is rejected: 400 error=Amount 0 this batch type requires that the amount is non-zero
BUG     the rejected file is not stored: GET /files/half-679011909 = 200 (file present: true)
        retrying the same create: 400 error=already exists
```

The workload has no assertion for this, so Antithesis did not find it. The driver's model also
treats any non-200 create as "file absent", which contradicts the spec; it is harmless only because
the generator sends valid files. The `create-error-still-stores` repro is kept, and shows the
documented behavior.

## 6. `GET /files/{id}/contents` answers 200 with an empty body on errors

**What happens.** Any failure of the contents endpoint (the file doesn't exist, was deleted, or
can't be built) produces `200 OK` with an empty body instead of an error status:

```
OK      GET /files/no-such-file-406726047: 404 {"error":"not found"}
BUG     GET /files/no-such-file-406726047/contents: 200 ""
BUG     GET /files/empty-410506394/contents: 200 ""
```

A client downloading a file to transmit gets success and an empty file. The spec's only response
for this endpoint is `200`, "File built successfully without errors".

**Cause.** The endpoint returns `getFileContentsResponse{Err: err}, nil` (`server/files.go:482`),
and the route encodes responses with `encodeTextResponse` (`server/routing.go:327`), which writes
only `io.Reader` responses and silently drops anything else, without checking the `errorer`
interface that the JSON encoder uses.

**Fix.** In `encodeTextResponse`, fall back to `encodeResponse` for non-reader responses.

**Found by** properties `a deleted file is not served` and `served file contents parse as a valid Nacha file`.

**Audit.** Confirmed; `curl` alone shows it (`GET /files/nope/contents` gives `200, 0 bytes`).
Upstream [#1047](https://github.com/moov-io/ach/issues/1047) (2022) reported exactly this symptom
and was closed as not reproducible, so the cause was never found. In the final run, all 156
counterexamples of `a deleted file is not served` and 141 of
`served file contents parse as a valid Nacha file` are this bug. The errors it hides are real:
server logs from the run show `not found` and `must have []*Batches or []*IATBatches to be built`
behind the empty 200s.

## 7. Reversing a file built with the batch API fails with 500

**What happens.** After `POST /files/{id}/batches`, the file's contents, segment, flatten and
balance all work, but `POST /files/{id}/reverse` fails:

```
BUG     reverse the file: 500 {"error":"cloning file for reversal: BatchCount calculated 2 is out-of-balance with file control 1"}
```

**Cause.** `ReverseFile` clones the stored file by writing it as Nacha (`server/service.go:388`)
without building it first, so the stale `FileControl` (and batch numbers) from creation fail
validation. Every other operation clones with `cloneFile` and calls `Create()` first.

**Fix.** Clone with `cloneFile` and `Create()` like the other operations.

**Audit.** Confirmed. In the final run, 144 counterexamples of `reversing a stored file succeeds`
are this bug (136 with a stale file control, 8 with stale batch numbers); the other 10 are #4.
[#2019](https://github.com/moov-io/ach/pull/2019) (in v1.71.2) changed how `ReverseFile` clones,
but kept writing without `Create()`.

## 8. Merging changes the stored files it merges

**What happens.** After `POST /merge`, the stored source files differ from before: their entries'
`lineNumber` fields are rewritten (`merge-changes-inputs`):

```
        merge with maxLines 12: 200
BUG     merging leaves stored file mergein-b-994743407 unchanged: 3 fields changed
        file.batches[0].entryDetails[0].lineNumber: 3 -> 8
        file.batches[0].entryDetails[1].lineNumber: 4 -> 9
        file.batches[1].entryDetails[0].lineNumber: 7 -> 10
```

**Cause.** `MergeFiles` (`server/service.go:341`) passes the repository's own `*ach.File` objects to
`ach.MergeFiles` with no copy, and the merged files share their `*EntryDetail` objects with them.
Building the merged files annotates those shared entries in place. Upstream fixed this aliasing for
the other service methods in [#1722](https://github.com/moov-io/ach/pull/1722), and for
`File.SegmentFile` in [#2035](https://github.com/moov-io/ach/pull/2035); merge was missed.

**Impact.** Low today: the fields seen changing are informational. But stored files and merged
files share mutable entries, any future in-place change to a merged file's entries would change
the source files, and the write is a data race with other readers of those files.

**Fix.** Clone each file in `MergeFiles` (as `cloneFile` does elsewhere), or copy entries in
`ach.MergeFiles`.

**Found by** the audit, while tracing the run's merge failures. No workload assertion checks it.

---

## What held

No failures, across all runs, for: merge line and dollar limits, merged entries keeping their
origin/destination routing, unique batch numbers and no repeated trace numbers within merged
batches, segment sides, reversal codes and dates, validity of every merged/segmented/flattened/
reversed/balanced file, 94-character records and 10-record blocking, CRLF line endings, and the
library's Nacha and JSON round trips.

## Ruled out: problems in the test, not in ach

Found while triaging, fixed in the workload, and not counted above:

- Two driver workers could pick the same batch to delete; the second got a correct 404.
- A batch added while its file's create was in flight was rejected (404, correctly), but the
  create's acknowledgement marked it stored in the model.
- Merged files are stored under a hash of their contents, so a later merge legitimately re-stores
  a deleted one; the "deleted file is not served" check now skips them.
- Balance offsets have no identification number, and reversal copies share entry IDs; the model
  keys entries by ID and transaction code, and server-made offsets by content.

## Audit

An independent review on 2026-12-18:

- **Guarantees.** Checked each finding against `openapi.yaml`, `docs/`, the README, doc comments
  and upstream issues. Only #5 failed: it is documented behavior.
- **Code.** Every cited location matches v1.71.2.
- **Repros.** Ran every repro against a stock server at v1.71.2, a `-race` build of it, and a server
  built from upstream `master` (`cf750ff`, 2026-12-18, which includes v1.71.3). All reproduce on
  both versions. No commit since v1.71.2 touches the code paths involved.
- **Run results.** All five runs below exist, were launched from commits in this repo's history,
  and used 66.5 compute hours. Every one of the final run's 778 counterexamples across its 9
  failing properties maps to a finding; none maps to #5. The counts quoted above come from that
  breakdown.
- **Instrumentation.** The tenant used reports no `Software was instrumented`, `Every instrumented
  module has symbols` or `Thread pausing was enabled` property for any release-69 `basic_test`
  run, so the run can't confirm symbols. The Dockerfiles build the server and driver with
  `antithesis-go-toolexec`, and `Antithesis SDK version is supported` lists two Go binaries on SDK
  0.9.0.
- **Workload notes.**
  - The driver treats a closed connection as an unknown outcome and moves on, so it missed the
    merge handler crashes in #3.
  - Its model of a rejected create contradicts the spec (see #5).
  - The generator's biases (2% "Offset" names, 10% huge amounts) shape how often findings
    appear, not how much they matter.

## Runs

All on the `basic_test` launcher, `resilient` faults (the server is a single in-memory node), the
driver excluded from faults. 66.5 compute hours in all, of a 300-hour budget.

| Run | Compute hours | Purpose |
| --- | --- | --- |
| `87c241836a0d06d172f8b0cde5a8df51-69-2` | 6.3 (cancelled) | first run; showed a double-delete bug in the driver |
| `8e45698cf8a16ff99b1d9221dafa37ae-69-2` | 5.9 (cancelled) | showed a create-acknowledgement bug in the driver |
| `0afa919f50284acba5b8c21077f5e5cf-69-2` | 5.7 (cancelled) | model state in failure details; confirmed both driver bugs |
| `2e626644336ee8d33d8146302f9431f1-69-2` | 24.3 | full run; failures all classified, plus three harness fixes (log volume, server memory, an unreached contents check) |
| `71004f8557ceea108c6ecd83b84855e3-69-2` | 24.3 | final run: all 778 counterexamples classified to findings 1-4, 6 and 7 |

Instrumentation: the ach server's `github.com/moov-io/ach`, `.../server` and `.../cmd/server`
packages, and the driver with the in-process library (see the audit note above on symbols).
