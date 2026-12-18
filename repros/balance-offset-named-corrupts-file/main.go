// Finding (#4, wider scope): when balancing deletes a real entry named "Offset", the
// balanced file can be stored in an invalid state, and the balance still answers 200:
//
//   - if the deleted entry has an addenda record, upsertOffsets lowers the batch's
//     EntryAddendaCount by 1, not by 1 + its addenda, so the stored control is too high;
//   - if it was the batch's only entry, the stored file has an empty batch.
//
// Batch validation is skipped (see contents-serves-invalid-file), so nothing rejects
// either file. Reversing it then fails.
//
//	ACH_URL=http://localhost:8080 go run ./balance-offset-named-corrupts-file
package main

import (
	"encoding/json"
	"fmt"

	"achrepros/internal/fx"
	"github.com/moov-io/ach"
)

func balanceAndReverse(label string, f *ach.File) {
	body, _ := json.Marshal(f)
	if st, out := fx.Do("POST", "/files/"+f.ID, body); st != 200 {
		panic(fmt.Sprintf("create: %d %s", st, out))
	}
	st, out := fx.Do("POST", "/files/"+f.ID+"/balance", `{"routingNumber":"231380104","accountNumber":"999","accountType":"checking"}`)
	var r struct{ ID string }
	_ = json.Unmarshal(out, &r)
	fmt.Printf("        %s: balance %d\n", label, st)
	st, out = fx.Do("GET", "/files/"+r.ID+"/validate", nil)
	fx.Check(st == 200, "%s: the stored balanced file is valid: %d %s", label, st, fx.ErrField(out))
	st, out = fx.Do("POST", "/files/"+r.ID+"/reverse", `{"effectiveEntryDate":"2027-01-05T00:00:00Z"}`)
	fx.Check(st == 200, "%s: the balanced file can be reversed: %d %s", label, st, fx.ErrField(out))
}

func main() {
	n := fx.Nonce()

	// A receiver named Offset whose entry carries remittance information.
	withAddenda := fx.Entry("E2", 22, 250_00, 2, "Offset")
	a := ach.NewAddenda05()
	a.PaymentRelatedInformation = "INVOICE 1234"
	withAddenda.AddAddenda05(a)
	withAddenda.AddendaRecordIndicator = 1
	balanceAndReverse("entry with addenda", fx.File(fmt.Sprintf("offaddenda-%d", n),
		fx.Batch("b1", fx.Entry("E1", 22, 100_00, 1, "JANE DOE"), withAddenda)))

	// A batch whose only entry pays a receiver named Offset.
	balanceAndReverse("only entry", fx.File(fmt.Sprintf("offonly-%d", n),
		fx.Batch("b1", fx.Entry("E1", 22, 100_00, 1, "JANE DOE")),
		fx.Batch("b2", fx.Entry("E2", 22, 250_00, 2, "Offset"))))
}
