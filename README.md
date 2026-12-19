# Bugs in moov-io/ach found with Antithesis

We tested [moov-io/ach](https://github.com/moov-io/ach) v1.71.2, its HTTP server and the library,
with [Antithesis](https://antithesis.com). This repo holds what we found: seven bugs, each with a
standalone repro that runs against a stock `go run ./cmd/server` without Antithesis.

- **All seven still reproduce on `master`** as of 2026-12-18 (`cf750ff`, which includes v1.71.3).
- **None is fixed upstream.** Two overlap existing issues: #6 is [#1047](https://github.com/moov-io/ach/issues/1047),
  and #4 relates to [#540](https://github.com/moov-io/ach/issues/540) and
  [#1656](https://github.com/moov-io/ach/issues/1656). The others are, as far as we can tell, not
  reported.
- **Each was checked against ach's own contract** (`openapi.yaml`, `docs/`, doc comments), so it
  breaks something ach promises, not just something we expected. One thing we first reported
  turned out to be documented behavior; it's listed under [Not bugs](#not-bugs).

[FINDINGS.md](FINDINGS.md) has the full write-up for each: what happens, the cause with file and
line, a suggested fix, and the evidence.

## The bugs, by fix

The numbers are stable IDs used throughout this repo. Several bugs share a cause, so they're
grouped by the change that would fix them, most significant first.

### 1. Handlers read stored files without copying them under the lock: #3, #8

- **#3 (high):** while a batch is added to or deleted from a file, a concurrent read of that file
  (`GET /files/{id}`, `/contents`, `/flatten`, `/segment`, `/balance`, `/reverse`, `/merge`) can
  return an untouched batch **twice**, or **drop** it. The file's control totals are recomputed to
  match, so nothing downstream notices. A `-race` build reports dozens of data races.
  `POST /merge` also crashes its handler with `index out of range` in `ach.(*outFile).add`;
  `net/http` recovers it, but the client's connection is closed with no response (895 of about
  31,000 merges in one run).
- **#8 (low):** `POST /merge` changes the stored files it merges. The merged files share
  `*EntryDetail` objects with them, so building the output rewrites their `lineNumber` fields.

**Cause:** `FindFile` returns the repository's own `*ach.File`. `DeleteBatch` and `StoreBatch`
change `file.Batches` in place under the lock, while handlers read it after the lock is released.
`cloneFile` copies the file, but only after the lock is released, and `MergeFiles` doesn't copy at
all (`server/service.go:341`). [#1722](https://github.com/moov-io/ach/pull/1722) and
[#2035](https://github.com/moov-io/ach/pull/2035) fixed the same aliasing in other places.

**Fix:** copy on write in the repository, or deep-copy in `FindFile` while holding the read
lock; and copy the files in `MergeFiles`.

Repros: [`batch-delete-race`](repros/batch-delete-race),
[`merge-segment-race`](repros/merge-segment-race), [`merge-changes-inputs`](repros/merge-changes-inputs)

### 2. `cloneFile` leaves `SkipAll` on every batch: #2

**#2 (high):** every file the server builds from a stored file skips batch and entry validation.

- Balancing a batch whose credits total over $99,999,999.99 answers 200, and `/contents` serves
  an offset entry **cut short by $100,000,000** (`2000000000` for a $120M offset), next to batch
  and file controls that keep the full total.
- `/contents` also serves, as 200, a stored file that `/validate` rejects.

**Cause:** `cloneFile` parses with `ValidateOpts{SkipAll: true}`, then restores the options with
`File.SetValidation`, which only resets the file and its header (`file.go:958`). This arrived with
[#1722](https://github.com/moov-io/ach/pull/1722). Separately, `numericField` keeps the last 10
digits of an amount that doesn't fit, the same truncation
[#1928](https://github.com/moov-io/ach/pull/1928) fixed for IAT and ADV entries.

**Fix:** make `SetValidation` (or `cloneFile`) reset the batches' options too. Reject, or split, an
offset larger than one entry can hold.

Repros: [`balance-offset-overflow`](repros/balance-offset-overflow),
[`contents-serves-invalid-file`](repros/contents-serves-invalid-file)

### 3. Offsets are identified by `IndividualName == "OFFSET"`: #1, #4

- **#1 (medium-high):** re-balancing a file that was read from Nacha text keeps its old offset and
  adds new ones. The reader keeps the field's padding (`"OFFSET                "`), so
  `upsertOffsets` finds nothing to remove. The old offset account is still debited, the new one
  gets a debit and a matching credit, and the file validates. A **change of offset account is
  silently ignored**, against `docs/balanced-offset.md` ("On each batch.Create() call the offset
  record will be re-tabulated"). The same happens in the library with `WithOffset` + `Create`.
- **#4 (low-medium):** balancing deletes a real entry whose receiver is named "Offset" (exact,
  unpadded, any case). This is the heuristic [#540](https://github.com/moov-io/ach/issues/540)
  asked about. It can also store a balanced file with a batch control that is too high (when the
  deleted entry has addenda, see [#1656](https://github.com/moov-io/ach/issues/1656)) or with an
  empty batch, and the balance still answers 200.

**Fix:** mark the offsets the library creates instead of matching on a free-text name. Trimming
spaces would fix #1, but would extend #4 to every file read from Nacha text. Note that the open
[#1657](https://github.com/moov-io/ach/pull/1657) copies a deleted entry's addenda onto the new
offset, which for a real receiver named "Offset" would move their remittance information onto the
bank's offset.

Repros: [`rebalance-keeps-old-offsets`](repros/rebalance-keeps-old-offsets),
[`balance-drops-offset-named`](repros/balance-drops-offset-named),
[`balance-offset-named-corrupts-file`](repros/balance-offset-named-corrupts-file)

### 4. `encodeTextResponse` drops errors: #6

**#6 (medium):** `GET /files/{id}/contents` answers **200 with an empty body** whenever it fails,
for a missing or deleted file, for example: `curl -i localhost:8080/files/nope/contents`. This is
the symptom in [#1047](https://github.com/moov-io/ach/issues/1047), which was closed as not
reproducible because creating a file and fetching its contents works. The failure is on the error
path: delete the file, and `GET /files/{id}` gives 404 while `/contents` gives 200 with 0 bytes.
The code is unchanged since v1.14.0.

**Cause and fix:** `encodeTextResponse` (`server/routing.go:327`) writes only `io.Reader` responses
and ignores the endpoint's `errorer`. Fall back to `encodeResponse` for anything else.

Repro: [`contents-error-200`](repros/contents-error-200)

### 5. `ReverseFile` writes the stored file without building it: #7

**#7 (low):** after `POST /files/{id}/batches`, `POST /files/{id}/reverse` fails with 500
(`BatchCount calculated 2 is out-of-balance with file control 1`), while contents, segment, flatten
and balance all work.

**Cause and fix:** `ReverseFile` (`server/service.go:388`) clones by writing the stored file as
Nacha without calling `Create()` first. Clone with `cloneFile` and `Create()`, as the other
operations do.

Repro: [`reverse-after-add-batch`](repros/reverse-after-add-batch)

## Reproduce

```sh
git clone https://github.com/moov-io/ach && cd ach     # v1.71.2 or master
go run ./cmd/server -http.addr :8080 -admin.addr :9090 &

cd <this repo>/repros
for r in rebalance-keeps-old-offsets balance-offset-overflow contents-serves-invalid-file \
         balance-drops-offset-named balance-offset-named-corrupts-file contents-error-200 \
         reverse-after-add-batch merge-changes-inputs; do
  echo "== $r"; ACH_URL=http://localhost:8080 go run ./$r
done

# The races depend on timing; each runs for up to 90 seconds.
ACH_URL=http://localhost:8080 go run ./batch-delete-race
ACH_URL=http://localhost:8080 go run ./merge-segment-race segment
ACH_URL=http://localhost:8080 go run ./merge-segment-race merge
```

Each repro prints `BUG` for behavior that breaks the guarantee and `OK` for behavior that holds.
The deterministic ones fail every time. `batch-delete-race` and `segment` usually fail within a
few dozen reads; `merge` returns a wrong file only rarely, but shows closed connections within
seconds. Building the server with `-race` shows the data races directly. See
[repros/README.md](repros/README.md).

## Not bugs

**A create that fails validation still stores the file and answers 400 (#5).** We first reported
this, then found that `openapi.yaml` documents it: "The service stores a File that fails
validation, and the 400 response has the File ID so the File can be fixed with other calls." The
repro is kept as [`create-error-still-stores`](repros/create-error-still-stores) and labeled as
documented behavior.

## How we found them

The workload in [`antithesis/`](antithesis) runs one instrumented ach server and a Go driver that
sends every server operation concurrently: create, add and delete batches, delete files, read,
merge, segment, flatten, balance and reverse. It checks each response against a model of what
the server should hold, with a unique ID on every entry so each returned entry can be traced. It
also checks the library in-process. Antithesis explores the interleavings, including pausing
threads inside the server.

Across five runs (66.5 compute hours), every failing check in the final run traced to one of the
seven bugs above. False positives in our own test, found and fixed along the way, are listed in
[FINDINGS.md](FINDINGS.md#ruled-out-problems-in-the-test-not-in-ach).

| Path | Contents |
| --- | --- |
| [`FINDINGS.md`](FINDINGS.md) | Full write-up of every finding |
| [`repros/`](repros) | Standalone repros, one or more per finding |
| [`antithesis/`](antithesis) | The workload: server image, driver, compose config, scripts |
| [`runs.txt`](runs.txt) | The Antithesis runs behind the report |
