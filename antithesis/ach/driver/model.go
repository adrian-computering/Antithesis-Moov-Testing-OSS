package main

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moov-io/ach"
)

// Logical clock: every request records the tick it was sent at and the tick its
// outcome arrived at, so checks allow every outcome consistent with what overlapped.
var clock atomic.Int64

func tick() int64 { return clock.Add(1) }

// entryRec is what the workload sent for one entry, keyed by IdentificationNumber.
type entryRec struct {
	Key     string
	Trace   string
	Code    int
	Amount  int
	RDFI    string
	Account string
	Name    string
	Addenda string
}

func recOf(ed *ach.EntryDetail) entryRec {
	var add []string
	for _, a := range ed.Addenda05 {
		add = append(add, strings.TrimSpace(a.PaymentRelatedInformation))
	}
	key := strings.TrimSpace(ed.IdentificationNumber)
	if !strings.HasPrefix(key, "E") {
		// Entries the server made (balance offsets) have no workload ID: key them by content.
		key = fmt.Sprintf("X|%s|%d|%s|%s|%s", strings.TrimSpace(ed.TraceNumber), ed.Amount,
			strings.TrimSpace(ed.RDFIIdentification), strings.TrimSpace(ed.DFIAccountNumber), strings.TrimSpace(ed.IndividualName))
	}
	return entryRec{
		Key:     key,
		Trace:   strings.TrimSpace(ed.TraceNumber),
		Code:    ed.TransactionCode,
		Amount:  ed.Amount,
		RDFI:    strings.TrimSpace(ed.RDFIIdentification) + strings.TrimSpace(ed.CheckDigit),
		Account: strings.TrimSpace(ed.DFIAccountNumber),
		Name:    strings.TrimSpace(ed.IndividualName),
		Addenda: strings.Join(add, "|"),
	}
}

// id identifies an entry in the expectation. Reversed copies of an entry share its
// Key but not its transaction code, and are different entries.
func (a entryRec) id() string { return fmt.Sprintf("%s#%d", a.Key, a.Code) }

// sameContent compares everything but the trace number, which some operations rewrite.
func (a entryRec) sameContent(b entryRec) bool {
	return a.Key == b.Key && a.Code == b.Code && a.Amount == b.Amount && a.RDFI == b.RDFI &&
		a.Account == b.Account && a.Name == b.Name && a.Addenda == b.Addenda
}

func (a entryRec) String() string {
	return fmt.Sprintf("%s/trace=%s/code=%d/amt=%d/rdfi=%s/acct=%s/name=%q/add=%q", a.Key, a.Trace, a.Code, a.Amount, a.RDFI, a.Account, a.Name, a.Addenda)
}

type batchRec struct {
	ID      string
	NoID    bool // the server doesn't know this batch's ID (created from Nacha text)
	Entries []entryRec
	// ticks; 0 = not happened
	AddSent, AddAcked, DelSent, DelAcked int64
	AddRejected                          bool
	DelAckedAt                           time.Time
}

// mustBePresent: acknowledged before the read started, and no delete sent before it ended.
func (b *batchRec) mustBePresent(start, end int64) bool {
	return b.AddAcked != 0 && b.AddAcked < start && (b.DelSent == 0 || b.DelSent > end)
}

// mayBePresent: add sent before the read ended, and no delete acknowledged before it started.
func (b *batchRec) mayBePresent(start, end int64) bool {
	if b.AddRejected {
		return false
	}
	return b.AddSent != 0 && b.AddSent < end && !(b.DelAcked != 0 && b.DelAcked < start)
}

type fileRec struct {
	ID      string
	Derived bool // produced by the server (merge, balance, reverse, flatten); immutable
	// Stored under a hash of its contents (merge output): another merge can store it again after a delete.
	ContentAddressed bool
	Origin           string
	Dest             string

	mu      sync.Mutex
	Batches []*batchRec

	CreateSent, CreateAcked, DelSent, DelAcked int64
}

type model struct {
	mu    sync.Mutex
	files map[string]*fileRec
	order []string
}

func newModel() *model { return &model{files: map[string]*fileRec{}} }

func (m *model) add(f *fileRec) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files[f.ID] = f
	m.order = append(m.order, f.ID)
}

func (m *model) live() []*fileRec {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*fileRec, 0, len(m.order))
	for _, id := range m.order {
		f := m.files[id]
		if f.DelSent == 0 {
			out = append(out, f)
		}
	}
	return out
}

func (m *model) count() int { return len(m.live()) }

// forget drops a file once its delete is acknowledged and no read can still overlap it.
func (m *model) forget(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.files, id)
	for i, x := range m.order {
		if x == id {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
}

// expectation is the range of entry multiplicities a read of a file may return.
type expectation struct {
	must map[string]int
	may  map[string]int
	recs map[string]entryRec
	// which batch each entry belongs to, for grouping checks
	batchOf map[string]string
}

func newExpectation() *expectation {
	return &expectation{must: map[string]int{}, may: map[string]int{}, recs: map[string]entryRec{}, batchOf: map[string]string{}}
}

// expect adds what a read of f during [start, end] may and must return.
func (e *expectation) expect(f *fileRec, start, end int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, b := range f.Batches {
		must := b.mustBePresent(start, end)
		may := b.mayBePresent(start, end)
		for _, r := range b.Entries {
			e.recs[r.id()] = r
			e.batchOf[r.id()] = b.ID
			if must {
				e.must[r.id()]++
			}
			if may {
				e.may[r.id()]++
			}
		}
	}
}

// check compares the entries a response returned with the expectation.
// It returns a description of every violation.
func (e *expectation) check(got []entryRec, matchTrace bool) []string {
	var problems []string
	counts := map[string]int{}
	for _, g := range got {
		counts[g.id()]++
		want, ok := e.recs[g.id()]
		if !ok {
			problems = append(problems, "unknown entry "+g.String())
			continue
		}
		if !want.sameContent(g) || (matchTrace && want.Trace != g.Trace) {
			problems = append(problems, fmt.Sprintf("entry changed: sent %s, got %s", want, g))
		}
	}
	keys := make([]string, 0, len(e.recs))
	for k := range e.recs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		c := counts[k]
		if c < e.must[k] {
			problems = append(problems, fmt.Sprintf("entry %s missing: got %d copies, want at least %d (name=%q)", k, c, e.must[k], e.recs[k].Name))
		}
		if c > e.may[k] {
			problems = append(problems, fmt.Sprintf("entry %s duplicated: got %d copies, want at most %d", k, c, e.may[k]))
		}
	}
	if len(problems) > 20 {
		problems = append(problems[:20], fmt.Sprintf("... and %d more", len(problems)-20))
	}
	return problems
}

func entriesOf(f *ach.File) []entryRec {
	var out []entryRec
	for _, b := range f.Batches {
		for _, ed := range b.GetEntries() {
			out = append(out, recOf(ed))
		}
	}
	return out
}

func recsFromBatch(b ach.Batcher) []entryRec {
	var out []entryRec
	for _, ed := range b.GetEntries() {
		out = append(out, recOf(ed))
	}
	return out
}

func isCredit(code int) bool {
	switch code {
	case ach.CheckingCredit, ach.SavingsCredit, ach.CheckingPrenoteCredit, ach.SavingsPrenoteCredit:
		return true
	}
	return false
}

func reversedCode(code int) int {
	switch code {
	case ach.CheckingCredit:
		return ach.CheckingDebit
	case ach.CheckingDebit:
		return ach.CheckingCredit
	case ach.SavingsCredit:
		return ach.SavingsDebit
	case ach.SavingsDebit:
		return ach.SavingsCredit
	case ach.CheckingPrenoteCredit:
		return ach.CheckingPrenoteDebit
	case ach.CheckingPrenoteDebit:
		return ach.CheckingPrenoteCredit
	}
	return -1
}

// summary describes the model's view of a file's batches, for assertion details.
func (f *fileRec) summary() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{fmt.Sprintf("file create sent=%d acked=%d del sent=%d acked=%d", f.CreateSent, f.CreateAcked, f.DelSent, f.DelAcked)}
	for _, b := range f.Batches {
		out = append(out, fmt.Sprintf("%s entries=%d add sent=%d acked=%d rejected=%v del sent=%d acked=%d noid=%v",
			b.ID, len(b.Entries), b.AddSent, b.AddAcked, b.AddRejected, b.DelSent, b.DelAcked, b.NoID))
	}
	return out
}

// prune drops batches whose delete was acknowledged long enough ago that no read
// still in flight (requests time out after 10 s) can have started before it.
// The caller holds f.mu.
func (f *fileRec) prune() {
	kept := f.Batches[:0]
	for _, b := range f.Batches {
		if b.DelAcked != 0 && time.Since(b.DelAckedAt) > time.Minute {
			continue
		}
		kept = append(kept, b)
	}
	f.Batches = kept
}
