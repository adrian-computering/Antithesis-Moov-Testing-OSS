# Antithesis workload for moov-io/ach

Tests the [moov-io/ach](https://github.com/moov-io/ach) HTTP server and library at release **v1.71.2**.

## What it tests

`ach/` deploys one instrumented `ach` server (built from the release tag) and a Go driver.
The driver is a [hegel](https://hegel.dev) concurrent state machine. It also links the ach
library (instrumented) and checks it in-process.

Rules, run concurrently against a shared set of up to 24 files:

| Rule | Request | Checked |
| --- | --- | --- |
| CreateFile | `POST /files/{id}` (JSON or Nacha text) | valid files are accepted |
| AddBatch / DeleteBatch | `POST /files/{id}/batches`, `DELETE .../batches/{bid}` | succeed on stored files |
| ReadContents | `GET /files/{id}/contents` (LF or CRLF) | parses as Nacha; holds exactly the entries the model allows; 94-char records; blocked to 10; deleted files 404 |
| ReadJSON | `GET /files/{id}` | same entry check |
| Merge | `POST /merge` with 1-4 stored files, optional `maxLines` / `maxDollarAmount` | every entry exactly once; valid output; line and dollar limits; routing kept; no duplicate trace in a batch; unique batch numbers |
| Segment | `POST /files/{id}/segment` | every entry once, on the right side; valid output |
| Flatten | `POST /files/{id}/flatten` | every entry once; valid output |
| Balance | `POST /files/{id}/balance` | every entry kept; every batch nets to zero |
| Reverse | `POST /files/{id}/reverse` | codes flipped, amounts kept, date set; valid output |
| DeleteFile | `DELETE /files/{id}` | later reads 404 |
| LibRoundTrip | in-process | Nacha and JSON round trips, flatten |

The model records, for every batch, the logical time its add and delete were sent and
acknowledged, so a read that overlaps a change may return either outcome but nothing else.
Every entry carries a unique identification number, so each returned entry is attributable.

Faults: `resilient` (the server is a single in-memory node; kills would lose all state by design).
The driver is excluded from faults. Thread pausing interleaves the server's request goroutines.

## Run it

```sh
cd antithesis/ach
scripts/local-run.sh 180        # local loop, 3 minutes; prints assertions that would fail
scripts/launch.sh 24            # Antithesis run with 24 compute hours
```

## Known findings

See `../FINDINGS.md` (each finding has a repro in `../repros`). The workload keeps the
assertions they fail, so expect these to fail until they're fixed: `balancing keeps every entry
exactly once` (#1, #4), `served file contents parse as a valid Nacha file` (#2, #6),
`a stored file holds exactly the entries written to it`, `a stored batch is served as one batch`,
`flattening/segmenting/merging keeps every entry exactly once` (#3), `a deleted file is not served`
(#6), and `reversing a stored file succeeds` (#7, and #4 for balanced files that were stored
invalid). In the final run, every counterexample of these properties maps to one of those
findings.

Known gaps, found by the audit in `../FINDINGS.md`:

- No assertion covers #5 (withdrawn: documented behavior) or #8 (merge changes its inputs).
- The model treats any non-200 create as "file absent". `openapi.yaml` says a create that fails
  validation still stores the file. The generator only sends valid files, so this doesn't fire
  today.
- A closed connection is treated as an unknown outcome and skipped, so the driver can't see
  requests whose handler crashed. Merges racing a batch change crash their handler this way (#3).
