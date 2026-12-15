package main

import (
	"fmt"
	"strconv"
	"sync/atomic"

	"github.com/moov-io/ach"
	"hegel.dev/go/hegel"
)

// Every entry the workload creates carries a unique IndividualIdentificationNumber,
// so any entry the server returns is attributable to exactly one entry we sent.
var nextEntryID atomic.Int64
var nextObjID atomic.Int64

func newObjID(prefix string) string {
	return fmt.Sprintf("%s%08d", prefix, nextObjID.Add(1))
}

// A handful of ODFIs and RDFIs, so batches and files collide on routing often.
var routingPrefixes = []string{"23138010", "12104288", "07100001", "01100001", "09100001"}

func routing(prefix string) string {
	return prefix + strconv.Itoa(ach.CalculateCheckDigit(prefix))
}

var accountChars = "0123456789ABCDEFGHJK-"
var nameChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZ abcdefghijklmnopqrstuvwxyz0123456789.,&'-"

func drawString(tc hegel.TestCase, alphabet string, min, max int) string {
	n := hegel.Draw(tc, hegel.Integers(min, max))
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[hegel.Draw(tc, hegel.Integers(0, len(alphabet)-1))]
	}
	return string(b)
}

type batchShape struct {
	sec       string
	svc       int
	companyID string
	odfi      string // 8 digits
	effDate   string
	desc      string
	discData  string
}

func drawBatchShape(tc hegel.TestCase) batchShape {
	s := batchShape{
		sec:       hegel.Draw(tc, hegel.SampledFrom([]string{ach.PPD, ach.CCD, ach.PPD})),
		svc:       hegel.Draw(tc, hegel.SampledFrom([]int{ach.MixedDebitsAndCredits, ach.MixedDebitsAndCredits, ach.CreditsOnly, ach.DebitsOnly})),
		companyID: hegel.Draw(tc, hegel.SampledFrom([]string{"121042882", "1234567890", "ACME00001"})),
		odfi:      hegel.Draw(tc, hegel.SampledFrom(routingPrefixes[:3])),
		effDate:   hegel.Draw(tc, hegel.SampledFrom([]string{"261216", "261217", "270104"})),
		desc:      hegel.Draw(tc, hegel.SampledFrom([]string{"PAYROLL", "VENDOR", "REFUND"})),
	}
	if hegel.Draw(tc, hegel.WeightedBooleans(0.2)) {
		s.discData = drawString(tc, nameChars, 1, 20)
	}
	return s
}

func amountFor(tc hegel.TestCase) int {
	switch hegel.Draw(tc, hegel.Integers(0, 9)) {
	case 0:
		return hegel.Draw(tc, hegel.Integers(1, 10))
	case 1:
		// Large amounts, toward the merge dollar limits and the 10-digit field.
		return hegel.Draw(tc, hegel.Integers(100_000_000, 9_999_999_999))
	default:
		return hegel.Draw(tc, hegel.Integers(1, 5_000_000))
	}
}

// drawEntry builds one entry for a batch of the given shape.
// seq is the trace sequence; a caller may reuse one to make duplicate trace numbers.
func drawEntry(tc hegel.TestCase, s batchShape, seq int) *ach.EntryDetail {
	ed := ach.NewEntryDetail()
	var codes []int
	switch s.svc {
	case ach.CreditsOnly:
		codes = []int{ach.CheckingCredit, ach.SavingsCredit, ach.CheckingPrenoteCredit}
	case ach.DebitsOnly:
		codes = []int{ach.CheckingDebit, ach.SavingsDebit, ach.CheckingPrenoteDebit}
	default:
		codes = []int{ach.CheckingCredit, ach.CheckingDebit, ach.SavingsCredit, ach.SavingsDebit, ach.CheckingPrenoteCredit}
	}
	ed.TransactionCode = hegel.Draw(tc, hegel.SampledFrom(codes))
	ed.SetRDFI(routing(hegel.Draw(tc, hegel.SampledFrom(routingPrefixes))))
	ed.DFIAccountNumber = drawString(tc, accountChars, 1, 17)
	if ed.TransactionCode == ach.CheckingPrenoteCredit || ed.TransactionCode == ach.CheckingPrenoteDebit {
		ed.Amount = 0
	} else {
		ed.Amount = amountFor(tc)
	}
	ed.IdentificationNumber = fmt.Sprintf("E%014d", nextEntryID.Add(1))
	ed.IndividualName = drawString(tc, "ABCDEFGHIJKLMNOPQRSTUVWXYZ", 1, 1) + drawString(tc, nameChars, 0, 21)
	if hegel.Draw(tc, hegel.WeightedBooleans(0.02)) {
		// A real receiver can be named like this; balancing must not mistake them for an offset.
		ed.IndividualName = hegel.Draw(tc, hegel.SampledFrom([]string{"Offset", "OFFSET"}))
	}
	if hegel.Draw(tc, hegel.WeightedBooleans(0.2)) {
		ed.DiscretionaryData = drawString(tc, "AB12", 2, 2)
	}
	ed.SetTraceNumber(s.odfi, seq)
	if hegel.Draw(tc, hegel.WeightedBooleans(0.25)) {
		a := ach.NewAddenda05()
		a.PaymentRelatedInformation = drawString(tc, nameChars, 1, 80)
		ed.AddAddenda05(a)
		ed.AddendaRecordIndicator = 1
	}
	ed.Category = ach.CategoryForward
	return ed
}

// drawBatch builds a valid batch with 1..maxEntries entries.
func drawBatch(tc hegel.TestCase, id string, maxEntries int, s batchShape) (ach.Batcher, error) {
	bh := ach.NewBatchHeader()
	bh.ID = id
	bh.ServiceClassCode = s.svc
	bh.CompanyName = "ACME CORP"
	bh.CompanyIdentification = s.companyID
	bh.StandardEntryClassCode = s.sec
	bh.CompanyEntryDescription = s.desc
	bh.CompanyDiscretionaryData = s.discData
	bh.EffectiveEntryDate = s.effDate
	bh.ODFIIdentification = s.odfi
	b, err := ach.NewBatch(bh)
	if err != nil {
		return nil, err
	}
	b.SetID(id)
	n := hegel.Draw(tc, hegel.Integers(1, maxEntries))
	seq := hegel.Draw(tc, hegel.Integers(1, 50))
	for i := 0; i < n; i++ {
		b.AddEntry(drawEntry(tc, s, seq))
		// Trace numbers inside one batch stay unique; duplicates come from other batches/files.
		seq += hegel.Draw(tc, hegel.Integers(1, 3))
	}
	if err := b.Create(); err != nil {
		return nil, err
	}
	return b, nil
}

type fileShape struct {
	origin, dest string
}

func drawFileShape(tc hegel.TestCase) fileShape {
	return fileShape{
		origin: routing(hegel.Draw(tc, hegel.SampledFrom(routingPrefixes[:2]))),
		dest:   routing(hegel.Draw(tc, hegel.SampledFrom(routingPrefixes[2:4]))),
	}
}

func drawFile(tc hegel.TestCase, id string, fs fileShape, nBatches, maxEntries int) (*ach.File, error) {
	f := ach.NewFile()
	f.ID = id
	f.Header = ach.NewFileHeader()
	f.Header.ID = id
	f.Header.ImmediateOrigin = fs.origin
	f.Header.ImmediateDestination = fs.dest
	f.Header.ImmediateOriginName = "ORIGIN BANK"
	f.Header.ImmediateDestinationName = "DEST BANK"
	f.Header.FileCreationDate = "261215"
	f.Header.FileCreationTime = "1200"
	f.Header.FileIDModifier = hegel.Draw(tc, hegel.SampledFrom([]string{"A", "B", "1"}))
	// Reusing one shape for several batches makes flatten and merge combine them.
	shape := drawBatchShape(tc)
	for i := 0; i < nBatches; i++ {
		if hegel.Draw(tc, hegel.WeightedBooleans(0.5)) {
			shape = drawBatchShape(tc)
		}
		b, err := drawBatch(tc, newObjID("B"), maxEntries, shape)
		if err != nil {
			return nil, err
		}
		b.GetHeader().BatchNumber = i + 1
		f.AddBatch(b)
	}
	if err := f.Create(); err != nil {
		return nil, err
	}
	return f, nil
}
