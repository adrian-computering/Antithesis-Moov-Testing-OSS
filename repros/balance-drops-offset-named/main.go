// Finding: POST /files/{id}/balance deletes every entry whose receiver
// (IndividualName) is "Offset", in any case, treating it as an earlier offset
// record, and the balanced file pays nobody for it.
//
//	ACH_URL=http://localhost:8080 go run ./balance-drops-offset-named
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"achrepros/internal/fx"
	"github.com/moov-io/ach"
)

func main() {
	id := fmt.Sprintf("bal-%d", fx.Nonce())
	f := fx.File(id, fx.Batch("b1",
		fx.Entry("E1", 22, 100_00, 1, "JANE DOE"),
		fx.Entry("E2", 22, 250_00, 2, "Offset"), // a real receiver who happens to be named Offset
	))
	body, _ := json.Marshal(f)
	st, _ := fx.Do("POST", "/files/"+id, body)
	fx.Check(st == 200, "create a file paying JANE DOE $100 and Offset $250: %d", st)

	st, out := fx.Do("POST", "/files/"+id+"/balance", `{"routingNumber":"231380104","accountNumber":"999","accountType":"checking","description":"OFFSET"}`)
	fx.Check(st == 200, "balance it: %d %s", st, out)
	var r struct{ ID string }
	_ = json.Unmarshal(out, &r)
	_, txt := fx.Do("GET", "/files/"+r.ID+"/contents", nil)
	bf, err := ach.NewReader(bytes.NewReader(txt)).Read()
	if err != nil {
		panic(err)
	}
	var credits, offsetDebit int
	found := false
	for _, ed := range bf.Batches[0].GetEntries() {
		fmt.Printf("        entry %-15s code=%d amount=%d name=%q\n", strings.TrimSpace(ed.IdentificationNumber), ed.TransactionCode, ed.Amount, strings.TrimSpace(ed.IndividualName))
		if strings.TrimSpace(ed.IdentificationNumber) == "E2" {
			found = true
		}
		if ed.TransactionCode == 22 {
			credits += ed.Amount
		} else {
			offsetDebit += ed.Amount
		}
	}
	fx.Check(found, "the $250 credit to the receiver named Offset survives balancing")
	fx.Check(offsetDebit == 350_00, "the offset debit covers both credits: got %d, want %d", offsetDebit, 350_00)
}
