// Finding: balancing a file that was uploaded as Nacha text, and already has
// offset records, keeps the old offsets and adds new ones. The result debits
// the old offset account and debits and credits the new one.
//
// Cause: Batch.upsertOffsets matches earlier offsets with
// strings.EqualFold(entry.IndividualName, "OFFSET"), but the Nacha reader keeps
// the field's padding ("OFFSET                "), so nothing matches.
//
//	ACH_URL=http://localhost:8080 go run ./rebalance-keeps-old-offsets
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"achrepros/internal/fx"
	"github.com/moov-io/ach"
)

func balance(id, acct string) string {
	st, out := fx.Do("POST", "/files/"+id+"/balance", fmt.Sprintf(`{"routingNumber":"231380104","accountNumber":%q,"accountType":"checking","description":"OFFSET"}`, acct))
	if st != 200 {
		panic(fmt.Sprintf("balance: %d %s", st, out))
	}
	var r struct{ ID string }
	_ = json.Unmarshal(out, &r)
	return r.ID
}

func show(label, id string) *ach.File {
	_, txt := fx.Do("GET", "/files/"+id+"/contents", nil)
	f, err := ach.NewReader(bytes.NewReader(txt)).Read()
	if err != nil {
		panic(err)
	}
	for _, ed := range f.Batches[0].GetEntries() {
		fmt.Printf("        %-10s code=%d amount=%d name=%q account=%q\n", label, ed.TransactionCode, ed.Amount,
			strings.TrimSpace(ed.IndividualName), strings.TrimSpace(ed.DFIAccountNumber))
	}
	return &f
}

func main() {
	// 1. A file paying JANE $1.00, balanced against offset account OLD.
	id := fmt.Sprintf("rebal-%d", fx.Nonce())
	body, _ := json.Marshal(fx.File(id, fx.Batch("b1", fx.Entry("E1", 22, 100, 1, "JANE DOE"))))
	fx.Do("POST", "/files/"+id, body)
	_, txt := fx.Do("GET", "/files/"+balance(id, "OLD")+"/contents", nil)

	// 2. The balanced file arrives later as a Nacha file, as files exchanged between systems do.
	id2 := id + "-nacha"
	st, _ := fx.Do("POST", "/files/"+id2, txt)
	fx.Check(st == 200, "upload the balanced Nacha file: %d", st)
	show("uploaded", id2)

	// 3. Re-balance it against offset account NEW.
	f := show("rebalanced", balance(id2, "NEW"))
	var offsets int
	for _, ed := range f.Batches[0].GetEntries() {
		if strings.EqualFold(strings.TrimSpace(ed.IndividualName), "OFFSET") {
			offsets++
		}
	}
	fx.Check(offsets == 1, "re-balancing replaces the offset: %d offset records, want 1", offsets)
	fx.Check(f.Control.TotalDebitEntryDollarAmountInFile == 100, "file debits total $1.00: got %d", f.Control.TotalDebitEntryDollarAmountInFile)
}
