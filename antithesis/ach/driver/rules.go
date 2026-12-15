package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/antithesishq/antithesis-sdk-go/assert"
	"github.com/moov-io/ach"
	"hegel.dev/go/hegel"
)

const maxLiveFiles = 24

type driver struct {
	m *model

	seenMu     sync.Mutex
	seenMerged map[string]bool

	tombMu sync.Mutex
	tombs  []*fileRec // recently deleted files, for reads that must 404
}

var skipAll = &ach.ValidateOpts{SkipAll: true}

func (d *driver) pickFile(tc hegel.TestCase, wantBuilder bool) *fileRec {
	live := d.m.live()
	var c []*fileRec
	for _, f := range live {
		if wantBuilder && f.Derived {
			continue
		}
		c = append(c, f)
	}
	if len(c) == 0 {
		return nil
	}
	// Half the time, aim at the few newest files, so requests to the same file overlap.
	if len(c) > 3 && hegel.Draw(tc, hegel.Booleans()) {
		c = c[len(c)-3:]
	}
	return c[hegel.Draw(tc, hegel.Integers(0, len(c)-1))]
}

// fileMayBeAbsent: the file might not exist at some point in [start, end].
func fileMayBeAbsent(f *fileRec, start, end int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.CreateAcked == 0 || f.CreateAcked > start || (f.DelSent != 0 && f.DelSent < end)
}

// fileMustBeAbsent: the delete was acknowledged before the read started, and was sent
// after the create was acknowledged (a delete that overtakes its create deletes nothing).
func fileMustBeAbsent(f *fileRec, start int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.DelAcked != 0 && f.DelAcked < start && f.CreateAcked != 0 && f.CreateAcked < f.DelSent
}

func batchesMayBeEmpty(f *fileRec, start, end int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, b := range f.Batches {
		if b.mustBePresent(start, end) {
			return false
		}
	}
	return true
}

// ---------- create / batches / delete ----------

func (d *driver) RuleCreateFile(tc hegel.TestCase) {
	if d.m.count() >= maxLiveFiles {
		return
	}
	id := newObjID("F")
	big := hegel.Draw(tc, hegel.WeightedBooleans(0.15))
	maxEntries := 6
	if big {
		maxEntries = 40
	}
	f, err := drawFile(tc, id, drawFileShape(tc), hegel.Draw(tc, hegel.Integers(1, 4)), maxEntries)
	if err != nil {
		assert.Unreachable("the workload generates valid ACH files", map[string]any{"error": err.Error()})
		return
	}
	asText := hegel.Draw(tc, hegel.WeightedBooleans(0.3))
	var body []byte
	if asText {
		var buf bytes.Buffer
		if err := ach.NewWriter(&buf).Write(f); err != nil {
			assert.Unreachable("the workload generates valid ACH files", map[string]any{"error": err.Error()})
			return
		}
		body = buf.Bytes()
	} else {
		body, _ = json.Marshal(f)
	}

	rec := &fileRec{ID: id, Origin: f.Header.ImmediateOrigin, Dest: f.Header.ImmediateDestination}
	for _, b := range f.Batches {
		// Batch IDs aren't part of the Nacha format, so text-created batches can't be addressed by ID.
		rec.Batches = append(rec.Batches, &batchRec{ID: b.ID(), NoID: asText, Entries: recsFromBatch(b)})
	}
	start := tick()
	rec.CreateSent = start
	// The create's outcome applies to these batches only: other workers can add batches
	// to rec while the create is in flight, and those have outcomes of their own.
	initial := append([]*batchRec(nil), rec.Batches...)
	for _, b := range initial {
		b.AddSent = start
	}
	d.m.add(rec)

	r := do("POST", "/files/"+id, body)
	end := tick()
	rec.mu.Lock()
	switch {
	case r.Err != nil:
		// unknown outcome: the file may or may not exist
	case r.Status == http.StatusOK:
		rec.CreateAcked = end
		for _, b := range initial {
			b.AddAcked = end
		}
	default:
		for _, b := range initial {
			b.AddRejected = true
		}
	}
	rec.mu.Unlock()
	if r.Err == nil {
		assert.Always(r.Status == http.StatusOK, "the server accepts a valid ACH file", map[string]any{
			"file": id, "as_text": asText, "response": r.String(),
		})
	}
	assert.Sometimes(asText && r.Status == http.StatusOK, "a file is created from Nacha text", nil)
}

func (d *driver) RuleAddBatch(tc hegel.TestCase) {
	f := d.pickFile(tc, true)
	if f == nil {
		return
	}
	bid := newObjID("B")
	b, err := drawBatch(tc, bid, hegel.Draw(tc, hegel.SampledFrom([]int{3, 6, 30})), drawBatchShape(tc))
	if err != nil {
		assert.Unreachable("the workload generates valid ACH files", map[string]any{"error": err.Error()})
		return
	}
	body, _ := json.Marshal(b)
	br := &batchRec{ID: bid, Entries: recsFromBatch(b)}
	start := tick()
	f.mu.Lock()
	br.AddSent = start
	f.Batches = append(f.Batches, br)
	f.mu.Unlock()

	r := do("POST", "/files/"+f.ID+"/batches", body)
	end := tick()
	f.mu.Lock()
	switch {
	case r.Err != nil:
	case r.Status == http.StatusOK:
		br.AddAcked = end
	default:
		br.AddRejected = true
	}
	f.mu.Unlock()
	if r.Err == nil && !fileMayBeAbsent(f, start, end) {
		assert.Always(r.Status == http.StatusOK, "adding a valid batch to a stored file succeeds", map[string]any{
			"file": f.ID, "batch": bid, "response": r.String(),
		})
	}
}

func (d *driver) RuleDeleteBatch(tc hegel.TestCase) {
	f := d.pickFile(tc, true)
	if f == nil {
		return
	}
	f.mu.Lock()
	var cands []*batchRec
	for _, b := range f.Batches {
		if !b.NoID && b.DelSent == 0 && b.AddAcked != 0 {
			cands = append(cands, b)
		}
	}
	f.mu.Unlock()
	// Keep at least one batch, so most reads see a buildable file.
	if len(cands) < 2 {
		return
	}
	b := cands[hegel.Draw(tc, hegel.Integers(0, len(cands)-1))]
	// Claim the batch: another worker may have picked it since the candidates were listed.
	f.mu.Lock()
	if b.DelSent != 0 {
		f.mu.Unlock()
		return
	}
	start := tick()
	b.DelSent = start
	f.mu.Unlock()
	r := do("DELETE", "/files/"+f.ID+"/batches/"+b.ID, nil)
	end := tick()
	if r.Err == nil && r.Status == http.StatusOK {
		f.mu.Lock()
		b.DelAcked = end
		b.DelAckedAt = time.Now()
		f.prune()
		f.mu.Unlock()
	}
	if r.Err == nil && !fileMayBeAbsent(f, start, end) {
		assert.Always(r.Status == http.StatusOK, "deleting a stored batch succeeds", map[string]any{
			"file": f.ID, "batch": b.ID, "response": r.String(), "start": start, "end": end, "model": f.summary(),
		})
	}
}

func (d *driver) RuleDeleteFile(tc hegel.TestCase) {
	// Delete only when the store is getting full, so files live long enough to be used.
	if d.m.count() < maxLiveFiles/2 && !hegel.Draw(tc, hegel.WeightedBooleans(0.1)) {
		return
	}
	f := d.pickFile(tc, false)
	if f == nil {
		return
	}
	d.deleteFile(f)
}

func (d *driver) deleteFile(f *fileRec) {
	f.mu.Lock()
	if f.DelSent != 0 {
		f.mu.Unlock()
		return
	}
	f.DelSent = tick()
	f.mu.Unlock()
	r := do("DELETE", "/files/"+f.ID, nil)
	end := tick()
	if r.Err == nil && r.Status == http.StatusOK {
		f.mu.Lock()
		f.DelAcked = end
		f.mu.Unlock()
		d.m.forget(f.ID)
		if !f.ContentAddressed {
			d.tombMu.Lock()
			d.tombs = append(d.tombs, f)
			if len(d.tombs) > 8 {
				d.tombs = d.tombs[1:]
			}
			d.tombMu.Unlock()
		}
	}
	if r.Err == nil {
		assert.Always(r.Status == http.StatusOK, "deleting a file succeeds", map[string]any{"file": f.ID, "response": r.String()})
	}
}

// ---------- reads ----------

func (d *driver) pickReadTarget(tc hegel.TestCase) *fileRec {
	if hegel.Draw(tc, hegel.WeightedBooleans(0.1)) {
		d.tombMu.Lock()
		defer d.tombMu.Unlock()
		if len(d.tombs) > 0 {
			return d.tombs[hegel.Draw(tc, hegel.Integers(0, len(d.tombs)-1))]
		}
		return nil
	}
	return d.pickFile(tc, false)
}

func (d *driver) RuleReadContents(tc hegel.TestCase) {
	f := d.pickReadTarget(tc)
	if f == nil {
		return
	}
	var hdr []string
	crlf := hegel.Draw(tc, hegel.WeightedBooleans(0.3))
	if crlf {
		hdr = []string{"X-Line-Ending", "CRLF"}
	}
	start := tick()
	r := do("GET", "/files/"+f.ID+"/contents", nil, hdr...)
	end := tick()
	if r.Err != nil {
		return
	}
	if !fileMustBeAbsent(f, start) {
		// A stored file with at least one batch has contents to serve.
		readable := r.Status == http.StatusOK && len(r.Body) > 0
		ok := readable || fileMayBeAbsent(f, start, end) || batchesMayBeEmpty(f, start, end)
		assert.Always(ok, "the contents of a stored file can be read", map[string]any{"file": f.ID, "derived": f.Derived, "response": r.String()})
	}
	if r.Status != http.StatusOK {
		if fileMustBeAbsent(f, start) {
			assert.Always(r.Status == http.StatusNotFound || r.Status == http.StatusBadRequest, "a deleted file is not served", map[string]any{"file": f.ID, "response": r.String()})
		}
		return
	}
	assert.Always(!fileMustBeAbsent(f, start), "a deleted file is not served", map[string]any{"file": f.ID, "response": r.String()})
	if crlf && len(r.Body) > 0 {
		assert.Always(bytes.Contains(r.Body, []byte("\r\n")), "CRLF line endings are honored", map[string]any{"file": f.ID})
	}
	rd := ach.NewReader(bytes.NewReader(r.Body))
	got, err := rd.Read()
	assert.Always(err == nil, "served file contents parse as a valid Nacha file", map[string]any{
		"file": f.ID, "derived": f.Derived, "error": fmt.Sprint(err), "contents": truncate(string(r.Body), 4000),
	})
	if err != nil {
		return
	}
	d.checkFileAgainstModel(f, &got, start, end, "contents")
	checkLines(&got, r.Body)
}

func (d *driver) RuleReadJSON(tc hegel.TestCase) {
	f := d.pickReadTarget(tc)
	if f == nil {
		return
	}
	start := tick()
	r := do("GET", "/files/"+f.ID, nil)
	end := tick()
	if r.Err != nil {
		return
	}
	if r.Status != http.StatusOK {
		ok := fileMayBeAbsent(f, start, end)
		assert.Always(ok, "a stored file can be read as JSON", map[string]any{"file": f.ID, "response": r.String()})
		return
	}
	assert.Always(!fileMustBeAbsent(f, start), "a deleted file is not served", map[string]any{"file": f.ID, "response": r.String()})
	var wrap struct {
		File json.RawMessage `json:"file"`
	}
	if err := json.Unmarshal(r.Body, &wrap); err != nil || len(wrap.File) == 0 || string(wrap.File) == "null" {
		assert.Unreachable("file JSON responses decode", map[string]any{"file": f.ID, "error": fmt.Sprint(err), "response": r.String()})
		return
	}
	got, err := ach.FileFromJSONWith(wrap.File, skipAll)
	if err != nil {
		assert.Unreachable("file JSON responses decode", map[string]any{"file": f.ID, "error": err.Error(), "response": r.String()})
		return
	}
	d.checkFileAgainstModel(f, got, start, end, "json")
}

// checkFileAgainstModel checks that got holds exactly the entries the model allows, grouped as sent.
func (d *driver) checkFileAgainstModel(f *fileRec, got *ach.File, start, end int64, via string) {
	exp := newExpectation()
	exp.expect(f, start, end)
	entries := entriesOf(got)
	problems := exp.check(entries, true)
	var served []string
	for _, b := range got.Batches {
		served = append(served, fmt.Sprintf("%s n=%d entries=%d", b.ID(), b.GetHeader().BatchNumber, len(b.GetEntries())))
	}
	assert.Always(len(problems) == 0, "a stored file holds exactly the entries written to it", map[string]any{
		"file": f.ID, "derived": f.Derived, "via": via, "problems": problems, "start": start, "end": end,
		"model": f.summary(), "served_batches": served,
	})
	// Entries the workload sent in one batch stay together in one batch.
	split := []string{}
	byBatch := map[string]int{}
	for bi, b := range got.Batches {
		for _, ed := range b.GetEntries() {
			mb := exp.batchOf[recOf(ed).id()]
			if prev, ok := byBatch[mb]; ok && prev != bi && !f.Derived {
				split = append(split, mb)
			}
			byBatch[mb] = bi
		}
	}
	assert.Always(len(split) == 0, "a stored batch is served as one batch", map[string]any{"file": f.ID, "via": via, "split": split})
	if !f.Derived {
		// Sometimes the read overlapped a change to the same file.
		var overlapped bool
		for k := range exp.may {
			if exp.may[k] != exp.must[k] {
				overlapped = true
				break
			}
		}
		assert.Sometimes(overlapped, "a read overlaps a batch change to the same file", nil)
	}
}

// checkLines: every line of a served file is 94 characters.
func checkLines(f *ach.File, body []byte) {
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	bad := 0
	n := 0
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		n++
		if len(line) != 94 {
			bad++
		}
	}
	assert.Always(bad == 0, "every served record is 94 characters", map[string]any{"bad_lines": bad, "lines": n})
	assert.Always(n%10 == 0, "served files are blocked to a multiple of 10 records", map[string]any{"lines": n})
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}
