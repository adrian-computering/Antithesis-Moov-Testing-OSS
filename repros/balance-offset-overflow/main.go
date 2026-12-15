// Finding: balancing a batch whose credits (or debits) total more than the
// largest amount one entry can carry ($99,999,999.99) creates an offset entry
// that doesn't fit the 10-digit amount field. The server accepts and stores it;
// GET /files/{id}/contents then writes the amount with its leading digit cut
// off, so the served Nacha file's offset is short by $100,000,000 and its
// batch control no longer matches its entries.
//
//	ACH_URL=http://localhost:8080 go run ./balance-offset-overflow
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
	id := fmt.Sprintf("ovf-%d", fx.Nonce())
	// Two valid credits of $60,000,000.00 each: each fits the field, their sum doesn't.
	f := fx.File(id, fx.Batch("b1",
		fx.Entry("E1", 22, 6_000_000_000, 1, "JANE DOE"),
		fx.Entry("E2", 22, 6_000_000_000, 2, "JOHN ROE"),
	))
	body, _ := json.Marshal(f)
	st, _ := fx.Do("POST", "/files/"+id, body)
	fx.Check(st == 200, "create a batch with two $60,000,000.00 credits: %d", st)

	st, out := fx.Do("POST", "/files/"+id+"/balance", `{"routingNumber":"231380104","accountNumber":"999","accountType":"checking","description":"OFFSET"}`)
	fx.Check(st >= 400, "balancing is rejected, since the $120,000,000.00 offset can't be one entry: %d %s", st, strings.TrimSpace(string(out)))
	var r struct{ ID string }
	_ = json.Unmarshal(out, &r)
	if r.ID == "" {
		return
	}

	st, txt := fx.Do("GET", "/files/"+r.ID+"/contents", nil)
	fmt.Printf("        GET contents of the balanced file: %d\n", st)
	for _, line := range strings.Split(string(txt), "\n") {
		if strings.HasPrefix(line, "6") && strings.Contains(line, "OFFSET") {
			fmt.Printf("        offset record: %s\n", line)
			fmt.Printf("        amount field (cols 30-39): %s\n", line[29:39])
		}
		if strings.HasPrefix(line, "8") {
			fmt.Printf("        batch control: %s\n", line)
		}
	}
	_, err := ach.NewReader(bytes.NewReader(txt)).Read()
	fx.Check(err == nil, "the served Nacha file parses: %v", err)
}
