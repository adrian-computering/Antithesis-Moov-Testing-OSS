# moov-io/ach v1.71.2: findings

Target: [moov-io/ach](https://github.com/moov-io/ach) at its latest release, **v1.71.2**: the Go
library for Nacha ACH files and its HTTP server (`cmd/server`).

Method: an Antithesis workload (`antithesis/ach`) drives an instrumented ach server with a
concurrent, model-checked Go driver, and checks the library in-process. Every finding below was
confirmed in ach's own code and reproduced outside Antithesis with a standalone program in
`repros/`, against a stock `go run ./cmd/server` at v1.71.2. Each was checked to be a bug in ach,
not in the test: false positives the test produced along the way are listed at the end.

Ranked by impact: wrong money movement first, then lost or duplicated payments, then API
behavior that misleads clients.

| # | Finding | Impact | Trigger | Repro |
| - | --- | --- | --- | --- |
| 1 | Re-balancing a Nacha-uploaded file keeps old offsets and adds new ones | **High**: valid-looking file moves money twice | deterministic | `rebalance-keeps-old-offsets` |
| 2 | Reads racing a batch delete duplicate or drop whole batches | **High**: a downloaded or merged file pays a batch twice, or skips one | concurrent requests | `batch-delete-race` |
| 3 | Balancing deletes real entries whose receiver is named "Offset" | **High**: a payment silently disappears | deterministic, name-dependent | `balance-drops-offset-named` |
| 4 | A create that answers 400 still stores the file | Medium: rejected data is served; retries fail with "already exists" | deterministic | `create-error-still-stores` |
| 5 | `GET /files/{id}/contents` answers 200 with an empty body on any error | Medium: clients treat failures, even a missing file, as success | deterministic | `contents-error-200` |
| 6 | Reversing a file built with the batch API fails with 500 | Low: an advertised operation is unusable for the README's builder flow | deterministic | `reverse-after-add-batch` |

---

## 1. Re-balancing a Nacha-uploaded file keeps old offsets and adds new ones

**What happens.** `POST /files/{id}/balance` (and `Batch.WithOffset` + `Create` in the library) is
meant to *replace* a batch's offset records: `upsertOffsets` first removes "any Offset records
already on the batch", then adds new ones. For a file read from Nacha text, the removal matches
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

The batch still nets to zero, so the file validates and looks balanced, but it debits the old
offset account $1.00 and moves another $1.00 through the new one. Changing a file's offset account
(a routine operation) charges both accounts.

**Cause.** `batch.go:1358`, `strings.EqualFold(b.Entries[i].IndividualName, offsetIndividualName)`,
compares the raw field. The Nacha reader keeps the field's padding (`entryDetail.go:238`,
`ed.IndividualName = record[54:76]` gives `"OFFSET                "`), so the comparison fails for
every file that came from Nacha text: uploads, `GET .../contents` round trips, and reversals.
Files built in memory (or from JSON written by ach) have the unpadded name and work.

**Fix.** Compare `strings.TrimSpace(IndividualName)`. Consider identifying offsets by more than the
name (see #3).

**Found by** property `balancing keeps every entry exactly once` (an offset the model had seen
removed was returned again), in local runs and every Antithesis run.

## 2. Reads racing a batch delete duplicate or drop whole batches

**What happens.** While a batch is deleted from a stored file, a concurrent read of the same file
(`GET /files/{id}`, `/contents`, and every operation built on a read: `/flatten`, `/segment`,
`/balance`, `/reverse`, `/merge`) can return a different, untouched batch twice, or leave one out.
From the repro (a file of 30 batches; a writer deletes the first batch and appends a new one;
readers check every batch stored before the read and not deleted until after it):

```
BUG     flatten  read #195: batches no one touched during the read: [b46 returned 2 times b27 returned 0 times]
BUG     flatten  read #223: batches no one touched during the read: [b50 returned 2 times b25 returned 0 times]
BUG     json     read #474: batches no one touched during the read: [b78 returned 2 times]
```

A duplicated batch in a downloaded or merged file pays every entry in it twice; a dropped batch
skips payments, and the file's control totals are recomputed to match, so nothing downstream
notices.

**Cause.** The in-memory repository returns its own `*ach.File` (`server/repository.go:90`,
`FindFile`), and every handler reads `file.Batches` after the repository lock is released.
`DeleteBatch` (`server/repository.go:189`) removes a batch in place,
`file.Batches = append(file.Batches[:i], file.Batches[i+1:]...)`, under the lock, which shifts
the shared backing array under any reader walking it: the reader sees the next batch twice and
misses the one it skipped. `StoreBatch` appends under the lock while readers walk without it.
It is a Go data race. With the server built with `-race`, the repro fails within a few reads and
the detector reports 16 races, such as:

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
but too late.

**Found by** Antithesis: `a stored file holds exactly the entries written to it`,
`a stored batch is served as one batch`, `flattening/segmenting/merging keeps every entry exactly once`,
each mostly passing with rare failures, the signature of a race. Antithesis thread pausing makes
it frequent; on a laptop the repro hits it about once per hundred reads.

## 3. Balancing deletes real entries whose receiver is named "Offset"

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

**Cause.** `batch.go:1358`; the code's own TODO there points at moov-io/ach#540, asking whether the
heuristic should be stricter.

**Fix.** Mark offsets the library created (for example a flag on `EntryDetail`, or the offset's
account and routing number from `Batch.offset`) instead of matching on a free-text name.

**Found by** the workload's generator, which names 2% of receivers "Offset"; property
`balancing keeps every entry exactly once`.

## 4. A create that answers 400 still stores the file

**What happens.** `POST /files/{id}` with a file that fails validation answers 400 with the
validation error, but stores the half-parsed file anyway. It is then served by every endpoint, and
a client that fixes nothing and retries gets `already exists`:

```
OK      create is rejected: 400 error=Amount 0 this batch type requires that the amount is non-zero
BUG     the rejected file is not stored: GET /files/half-679011909 = 200 (file present: true)
        retrying the same create: 400 error=already exists
```

**Cause.** `server/files.go:98` stores `req.File` unconditionally; the parse error is only attached
to the response afterwards (`server/files.go:118`).

**Fix.** Don't store a file whose parse failed (or answer 2xx and document that invalid files are
kept).

## 5. `GET /files/{id}/contents` answers 200 with an empty body on errors

**What happens.** Any failure of the contents endpoint (the file doesn't exist, was deleted, or
can't be built) produces `200 OK` with an empty body instead of an error status:

```
OK      GET /files/no-such-file-406726047: 404 {"error":"not found"}
BUG     GET /files/no-such-file-406726047/contents: 200 ""
BUG     GET /files/empty-410506394/contents: 200 ""
```

A client downloading a file to transmit gets success and an empty file.

**Cause.** The endpoint returns `getFileContentsResponse{Err: err}, nil` (`server/files.go:482`),
and the route encodes responses with `encodeTextResponse` (`server/routing.go:327`), which writes
only `io.Reader` responses and silently drops anything else, without checking the `errorer`
interface that the JSON encoder uses.

**Fix.** In `encodeTextResponse`, fall back to `encodeResponse` for non-reader responses.

**Found by** properties `a deleted file is not served` and `served file contents parse as a valid Nacha file`.

## 6. Reversing a file built with the batch API fails with 500

**What happens.** After `POST /files/{id}/batches`, the file's contents, segment, flatten and
balance all work, but `POST /files/{id}/reverse` fails:

```
BUG     reverse the file: 500 {"error":"cloning file for reversal: BatchCount calculated 2 is out-of-balance with file control 1"}
```

**Cause.** `ReverseFile` clones the stored file by writing it as Nacha (`server/service.go:388`)
without building it first, so the stale `FileControl` from creation fails validation. Every other
operation clones with `cloneFile` and calls `Create()` first.

**Fix.** Clone with `cloneFile` and `Create()` like the other operations.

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
