package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/antithesishq/antithesis-sdk-go/assert"
	"github.com/moov-io/ach"
	"hegel.dev/go/hegel"
)

// registerDerived records a file the server produced and stored, with the entries it was observed to hold.
func (d *driver) registerDerived(id string, f *ach.File, at int64, contentAddressed bool) {
	if id == "" {
		return
	}
	d.m.mu.Lock()
	_, exists := d.m.files[id]
	d.m.mu.Unlock()
	if exists {
		return
	}
	rec := &fileRec{ID: id, Derived: true, ContentAddressed: contentAddressed, Origin: f.Header.ImmediateOrigin, Dest: f.Header.ImmediateDestination,
		CreateSent: at, CreateAcked: at}
	rec.Batches = []*batchRec{{ID: id + "/all", NoID: true, Entries: entriesOf(f), AddSent: at, AddAcked: at}}
	d.m.add(rec)
	if d.m.count() > maxLiveFiles+8 {
		d.deleteFile(rec)
	}
}

func decodeFile(raw json.RawMessage) (*ach.File, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	return ach.FileFromJSONWith(raw, skipAll)
}

// recordCount counts the records a file renders to, before block padding.
func recordCount(f *ach.File) int {
	n := 2
	for _, b := range f.Batches {
		n += 2
		for _, ed := range b.GetEntries() {
			n += 1 + len(ed.Addenda05)
			if ed.Addenda98 != nil || ed.Addenda99 != nil || ed.Addenda02 != nil {
				n++
			}
		}
	}
	return n
}

func sideTotals(f *ach.File) (credit, debit int64, nCredit, nDebit int) {
	for _, b := range f.Batches {
		for _, ed := range b.GetEntries() {
			if isCredit(ed.TransactionCode) {
				credit += int64(ed.Amount)
				nCredit++
			} else {
				debit += int64(ed.Amount)
				nDebit++
			}
		}
	}
	return
}

func validationErr(f *ach.File) error {
	// Validate a copy that went through the Nacha writer and reader, as a receiving bank would.
	var buf bytes.Buffer
	if err := ach.NewWriter(&buf).Write(f); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	if _, err := ach.NewReader(&buf).Read(); err != nil {
		return fmt.Errorf("read back: %w", err)
	}
	return f.Validate()
}

// ---------- merge ----------

func (d *driver) RuleMerge(tc hegel.TestCase) {
	n := hegel.Draw(tc, hegel.Integers(1, 4))
	var files []*fileRec
	for i := 0; i < n; i++ {
		f := d.pickFile(tc, false)
		if f == nil {
			return
		}
		files = append(files, f)
	}
	var cond *ach.Conditions
	switch hegel.Draw(tc, hegel.Integers(0, 3)) {
	case 0:
	case 1:
		cond = &ach.Conditions{MaxLines: hegel.Draw(tc, hegel.Integers(6, 60))}
	case 2:
		cond = &ach.Conditions{MaxDollarAmount: hegel.Draw(tc, hegel.Integers(int64(1), int64(20_000_000_000)))}
	case 3:
		cond = &ach.Conditions{MaxLines: hegel.Draw(tc, hegel.Integers(6, 200)), MaxDollarAmount: hegel.Draw(tc, hegel.Integers(int64(1_000_000), int64(5_000_000_000)))}
	}
	ids := make([]string, len(files))
	for i, f := range files {
		ids[i] = f.ID
	}
	body := map[string]any{"fileIDs": ids}
	if cond != nil {
		body["conditions"] = cond
	}
	start := tick()
	r := do("POST", "/merge", body)
	end := tick()
	if r.Err != nil {
		return
	}
	mayBeAbsent := false
	for _, f := range files {
		if fileMayBeAbsent(f, start, end) || batchesMayBeEmpty(f, start, end) {
			mayBeAbsent = true
		}
	}
	if r.Status != http.StatusOK {
		assert.Always(mayBeAbsent, "merging stored files succeeds", map[string]any{"files": ids, "conditions": cond, "response": r.String()})
		return
	}
	var out struct {
		Files []json.RawMessage `json:"files"`
	}
	if err := json.Unmarshal(r.Body, &out); err != nil {
		assert.Unreachable("file JSON responses decode", map[string]any{"error": err.Error(), "response": r.String()})
		return
	}
	exp := newExpectation()
	origins := map[string]string{}
	for _, f := range files {
		exp.expect(f, start, end)
		f.mu.Lock()
		for _, b := range f.Batches {
			for _, e := range b.Entries {
				origins[e.Key] = f.Origin + "->" + f.Dest
			}
		}
		f.mu.Unlock()
	}
	var all []entryRec
	var merged []*ach.File
	for i, raw := range out.Files {
		mf, err := decodeFile(raw)
		if err != nil || mf == nil {
			assert.Unreachable("file JSON responses decode", map[string]any{"index": i, "error": fmt.Sprint(err)})
			return
		}
		merged = append(merged, mf)
		all = append(all, entriesOf(mf)...)
	}
	problems := exp.check(all, true)
	assert.Always(len(problems) == 0, "merging keeps every entry exactly once", map[string]any{
		"files": ids, "conditions": cond, "outputs": len(merged), "problems": problems,
	})
	assert.Sometimes(len(merged) > 1, "a merge produces several files", nil)

	for i, mf := range merged {
		verr := validationErr(mf)
		assert.Always(verr == nil, "merged files are valid Nacha files", map[string]any{"files": ids, "index": i, "conditions": cond, "error": fmt.Sprint(verr)})

		route := mf.Header.ImmediateOrigin + "->" + mf.Header.ImmediateDestination
		wrongRoute := 0
		for _, e := range entriesOf(mf) {
			if o, ok := origins[e.Key]; ok && o != route {
				wrongRoute++
			}
		}
		assert.Always(wrongRoute == 0, "merged entries keep their file's origin and destination", map[string]any{"files": ids, "index": i, "route": route, "wrong": wrongRoute})

		dupTraces := []string{}
		batchNums := map[int]bool{}
		dupBatchNums := 0
		for _, b := range mf.Batches {
			traces := map[string]bool{}
			for _, ed := range b.GetEntries() {
				if traces[ed.TraceNumber] {
					dupTraces = append(dupTraces, ed.TraceNumber)
				}
				traces[ed.TraceNumber] = true
			}
			if batchNums[b.GetHeader().BatchNumber] {
				dupBatchNums++
			}
			batchNums[b.GetHeader().BatchNumber] = true
		}
		assert.Always(len(dupTraces) == 0, "a merged batch never repeats a trace number", map[string]any{"files": ids, "index": i, "dups": dupTraces})
		assert.Always(dupBatchNums == 0, "batch numbers in a merged file are unique", map[string]any{"files": ids, "index": i})

		if cond != nil && cond.MaxLines > 0 {
			lines := recordCount(mf)
			assert.Always(lines <= cond.MaxLines, "merged files respect the line limit", map[string]any{
				"files": ids, "index": i, "lines": lines, "max_lines": cond.MaxLines,
			})
			assert.Sometimes(lines == cond.MaxLines, "a merged file fills the line limit exactly", nil)
		}
		if cond != nil && cond.MaxDollarAmount > 0 {
			c, dbt, nc, nd := sideTotals(mf)
			assert.Always((c <= cond.MaxDollarAmount || nc <= 1) && (dbt <= cond.MaxDollarAmount || nd <= 1),
				"merged files respect the dollar limit", map[string]any{
					"files": ids, "index": i, "credit": c, "debit": dbt, "max": cond.MaxDollarAmount,
				})
		}
	}
	// Merged files are stored by the server under a hash of their contents, so different merges
	// can return the same ID. Track each ID at most once, so a delete of it is never followed by
	// a registration that assumes it still exists.
	// Delete the rest, so the server's memory stays bounded, unless an earlier merge registered the same ID.
	for _, mf := range merged {
		track := hegel.Draw(tc, hegel.WeightedBooleans(0.3))
		d.seenMu.Lock()
		seen := d.seenMerged[mf.ID]
		d.seenMerged[mf.ID] = true
		var drop bool
		if !seen && track {
			d.registerDerived(mf.ID, mf, end, true)
		} else {
			d.m.mu.Lock()
			_, registered := d.m.files[mf.ID]
			d.m.mu.Unlock()
			drop = !registered
		}
		d.seenMu.Unlock()
		if drop {
			do("DELETE", "/files/"+mf.ID, nil)
		}
	}
}

// ---------- segment ----------

func (d *driver) RuleSegment(tc hegel.TestCase) {
	f := d.pickFile(tc, false)
	if f == nil {
		return
	}
	start := tick()
	r := do("POST", "/files/"+f.ID+"/segment", "{}")
	end := tick()
	if r.Err != nil {
		return
	}
	if r.Status != http.StatusOK {
		assert.Always(fileMayBeAbsent(f, start, end) || batchesMayBeEmpty(f, start, end), "segmenting a stored file succeeds", map[string]any{"file": f.ID, "response": r.String(), "start": start, "end": end, "model": f.summary()})
		return
	}
	var out struct {
		CreditFile json.RawMessage `json:"creditFile"`
		DebitFile  json.RawMessage `json:"debitFile"`
	}
	if err := json.Unmarshal(r.Body, &out); err != nil {
		assert.Unreachable("file JSON responses decode", map[string]any{"error": err.Error()})
		return
	}
	cf, err1 := decodeFile(out.CreditFile)
	df, err2 := decodeFile(out.DebitFile)
	if err1 != nil || err2 != nil {
		assert.Unreachable("file JSON responses decode", map[string]any{"error": fmt.Sprint(err1, err2)})
		return
	}
	exp := newExpectation()
	exp.expect(f, start, end)
	var all []entryRec
	wrongSide := 0
	for _, side := range []struct {
		f      *ach.File
		credit bool
	}{{cf, true}, {df, false}} {
		if side.f == nil {
			continue
		}
		for _, e := range entriesOf(side.f) {
			if isCredit(e.Code) != side.credit {
				wrongSide++
			}
			all = append(all, e)
		}
		if len(side.f.Batches) > 0 {
			verr := validationErr(side.f)
			assert.Always(verr == nil, "segmented files are valid Nacha files", map[string]any{"file": f.ID, "credit": side.credit, "error": fmt.Sprint(verr)})
		}
	}
	for _, side := range []*ach.File{cf, df} {
		if side != nil && side.ID != "" {
			do("DELETE", "/files/"+side.ID, nil)
		}
	}
	problems := exp.check(all, true)
	assert.Always(len(problems) == 0, "segmenting keeps every entry exactly once", map[string]any{"file": f.ID, "problems": problems})
	assert.Always(wrongSide == 0, "segmented entries land in the file for their side", map[string]any{"file": f.ID, "wrong": wrongSide})
}

// ---------- flatten ----------

func (d *driver) RuleFlatten(tc hegel.TestCase) {
	f := d.pickFile(tc, false)
	if f == nil {
		return
	}
	start := tick()
	r := do("POST", "/files/"+f.ID+"/flatten", nil)
	end := tick()
	if r.Err != nil {
		return
	}
	if r.Status != http.StatusOK {
		assert.Always(fileMayBeAbsent(f, start, end) || batchesMayBeEmpty(f, start, end), "flattening a stored file succeeds", map[string]any{"file": f.ID, "response": r.String(), "start": start, "end": end, "model": f.summary()})
		return
	}
	var out struct {
		ID   string          `json:"id"`
		File json.RawMessage `json:"file"`
	}
	if err := json.Unmarshal(r.Body, &out); err != nil {
		assert.Unreachable("file JSON responses decode", map[string]any{"error": err.Error()})
		return
	}
	ff, err := decodeFile(out.File)
	if err != nil || ff == nil {
		assert.Unreachable("file JSON responses decode", map[string]any{"error": fmt.Sprint(err)})
		return
	}
	exp := newExpectation()
	exp.expect(f, start, end)
	problems := exp.check(entriesOf(ff), true)
	assert.Always(len(problems) == 0, "flattening keeps every entry exactly once", map[string]any{"file": f.ID, "problems": problems})
	verr := validationErr(ff)
	assert.Always(verr == nil, "flattened files are valid Nacha files", map[string]any{"file": f.ID, "error": fmt.Sprint(verr)})
	f.mu.Lock()
	nb := 0
	for _, b := range f.Batches {
		if b.mustBePresent(start, end) {
			nb++
		}
	}
	f.mu.Unlock()
	assert.Sometimes(len(ff.Batches) < nb, "flatten combines batches", nil)
	if out.ID != "" {
		d.registerDerived(out.ID, ff, end, false)
	}
}

// ---------- balance ----------

func (d *driver) RuleBalance(tc hegel.TestCase) {
	f := d.pickFile(tc, false)
	if f == nil {
		return
	}
	off := ach.Offset{
		RoutingNumber: routing(hegel.Draw(tc, hegel.SampledFrom(routingPrefixes))),
		AccountNumber: "OFFSET" + drawString(tc, "0123456789", 1, 8),
		AccountType:   hegel.Draw(tc, hegel.SampledFrom([]ach.OffsetAccountType{ach.OffsetChecking, ach.OffsetSavings})),
		Description:   "OFFSET",
	}
	start := tick()
	r := do("POST", "/files/"+f.ID+"/balance", off)
	end := tick()
	if r.Err != nil {
		return
	}
	if r.Status != http.StatusOK {
		assert.Always(fileMayBeAbsent(f, start, end) || batchesMayBeEmpty(f, start, end), "balancing a stored file succeeds", map[string]any{"file": f.ID, "response": r.String(), "start": start, "end": end, "model": f.summary()})
		return
	}
	var out struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(r.Body, &out)
	if out.ID == "" {
		assert.Unreachable("file JSON responses decode", map[string]any{"response": r.String()})
		return
	}
	r2 := do("GET", "/files/"+out.ID+"/contents", nil)
	if r2.Err != nil {
		return
	}
	assert.Always(r2.Status == http.StatusOK, "a balanced file is stored", map[string]any{"file": f.ID, "balanced": out.ID, "response": r2.String()})
	if r2.Status != http.StatusOK {
		return
	}
	bf, err := ach.NewReader(bytes.NewReader(r2.Body)).Read()
	assert.Always(err == nil, "served file contents parse as a valid Nacha file", map[string]any{"file": out.ID, "error": fmt.Sprint(err), "contents": truncate(string(r2.Body), 4000)})
	if err != nil {
		return
	}
	exp := newExpectation()
	exp.expect(f, start, end)
	// Balancing replaces the offsets of an earlier balance. Those are the server's own
	// entries (no workload ID); a receiver the workload named "Offset" is not one of them.
	for id, e := range exp.recs {
		if strings.HasPrefix(e.Key, "X|") && strings.EqualFold(e.Name, "OFFSET") {
			delete(exp.recs, id)
			delete(exp.must, id)
			delete(exp.may, id)
		}
	}
	var orig []entryRec
	unbalanced := []string{}
	for _, b := range bf.Batches {
		var c, dbt int64
		offsets := 0
		for _, ed := range b.GetEntries() {
			e := recOf(ed)
			if e.Account == off.AccountNumber && strings.TrimSpace(ed.IndividualName) == "OFFSET" {
				offsets++
			} else {
				orig = append(orig, e)
			}
			if isCredit(ed.TransactionCode) {
				c += int64(ed.Amount)
			} else {
				dbt += int64(ed.Amount)
			}
		}
		if c != dbt {
			unbalanced = append(unbalanced, fmt.Sprintf("batch %d credits=%d debits=%d offsets=%d", b.GetHeader().BatchNumber, c, dbt, offsets))
		}
	}
	problems := exp.check(orig, true)
	assert.Always(len(problems) == 0, "balancing keeps every entry exactly once", map[string]any{"file": f.ID, "problems": problems})
	assert.Always(len(unbalanced) == 0, "every batch of a balanced file nets to zero", map[string]any{"file": f.ID, "balanced": out.ID, "batches": unbalanced})
	d.registerDerived(out.ID, &bf, end, false)
}

// ---------- reverse ----------

func (d *driver) RuleReverse(tc hegel.TestCase) {
	f := d.pickFile(tc, false)
	if f == nil {
		return
	}
	start := tick()
	r := do("POST", "/files/"+f.ID+"/reverse", map[string]string{"effectiveEntryDate": "2027-01-05T00:00:00Z"})
	end := tick()
	if r.Err != nil {
		return
	}
	if r.Status != http.StatusOK {
		assert.Always(fileMayBeAbsent(f, start, end) || batchesMayBeEmpty(f, start, end), "reversing a stored file succeeds", map[string]any{"file": f.ID, "response": r.String()})
		return
	}
	var out struct {
		ID   string          `json:"id"`
		File json.RawMessage `json:"file"`
	}
	if err := json.Unmarshal(r.Body, &out); err != nil {
		assert.Unreachable("file JSON responses decode", map[string]any{"error": err.Error()})
		return
	}
	rf, err := decodeFile(out.File)
	if err != nil || rf == nil {
		assert.Unreachable("file JSON responses decode", map[string]any{"error": fmt.Sprint(err)})
		return
	}
	// Undo the reversal on what we got, then compare with the model.
	var undone []entryRec
	bad := []string{}
	for _, e := range entriesOf(rf) {
		orig := reversedCode(e.Code)
		if orig < 0 {
			bad = append(bad, e.String())
			continue
		}
		e.Code = orig
		undone = append(undone, e)
	}
	exp := newExpectation()
	exp.expect(f, start, end)
	problems := exp.check(undone, false)
	assert.Always(len(problems) == 0 && len(bad) == 0, "reversing flips every entry and keeps its amount", map[string]any{"file": f.ID, "problems": problems, "bad_codes": bad})
	for _, b := range rf.Batches {
		assert.Always(b.GetHeader().EffectiveEntryDate == "270105", "a reversal uses the requested effective date", map[string]any{"file": f.ID, "date": b.GetHeader().EffectiveEntryDate})
	}
	verr := validationErr(rf)
	assert.Always(verr == nil, "reversed files are valid Nacha files", map[string]any{"file": f.ID, "error": fmt.Sprint(verr)})
	d.registerDerived(out.ID, rf, end, false)
}

// ---------- in-process library checks ----------

// RuleLibRoundTrip checks the library itself: a file survives Nacha text and JSON round trips.
func (d *driver) RuleLibRoundTrip(tc hegel.TestCase) {
	f, err := drawFile(tc, newObjID("L"), drawFileShape(tc), hegel.Draw(tc, hegel.Integers(1, 5)), 12)
	if err != nil {
		assert.Unreachable("the workload generates valid ACH files", map[string]any{"error": err.Error()})
		return
	}
	want := entriesOf(f)
	exp := newExpectation()
	for _, e := range want {
		exp.recs[e.id()] = e
		exp.must[e.id()]++
		exp.may[e.id()]++
	}
	var buf bytes.Buffer
	if err := ach.NewWriter(&buf).Write(f); err != nil {
		assert.Unreachable("the library writes a valid file", map[string]any{"error": err.Error()})
		return
	}
	text := buf.String()
	rf, err := ach.NewReader(strings.NewReader(text)).Read()
	assert.Always(err == nil, "the library reads back the files it writes", map[string]any{"error": fmt.Sprint(err), "contents": truncate(text, 4000)})
	if err == nil {
		p := exp.check(entriesOf(&rf), true)
		assert.Always(len(p) == 0, "a Nacha round trip keeps every entry", map[string]any{"problems": p})
		assert.Always(rf.Control.TotalCreditEntryDollarAmountInFile == f.Control.TotalCreditEntryDollarAmountInFile &&
			rf.Control.TotalDebitEntryDollarAmountInFile == f.Control.TotalDebitEntryDollarAmountInFile &&
			rf.Control.EntryHash == f.Control.EntryHash, "a Nacha round trip keeps the file control totals", map[string]any{
			"wrote": f.Control.String(), "read": rf.Control.String(),
		})
	}
	js, err := json.Marshal(f)
	if err != nil {
		assert.Unreachable("the library writes a valid file", map[string]any{"error": err.Error()})
		return
	}
	jf, err := ach.FileFromJSON(js)
	assert.Always(err == nil, "the library reads back the JSON it writes", map[string]any{"error": fmt.Sprint(err)})
	if err == nil {
		p := exp.check(entriesOf(jf), true)
		assert.Always(len(p) == 0, "a JSON round trip keeps every entry", map[string]any{"problems": p})
	}
	// Flatten, in-process.
	ff, err := f.FlattenBatches()
	assert.Always(err == nil, "the library flattens a valid file", map[string]any{"error": fmt.Sprint(err)})
	if err == nil {
		p := exp.check(entriesOf(ff), true)
		assert.Always(len(p) == 0, "flattening keeps every entry exactly once", map[string]any{"problems": p, "in_process": true})
	}
}
