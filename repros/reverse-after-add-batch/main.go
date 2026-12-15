// Finding: POST /files/{id}/reverse returns 500 for a file whose batches were
// added with POST /files/{id}/batches, though every other operation on it works.
//
//	ACH_URL=http://localhost:8080 go run ./reverse-after-add-batch
package main

import (
	"encoding/json"
	"fmt"

	"achrepros/internal/fx"
)

func main() {
	id := fmt.Sprintf("rev-%d", fx.Nonce())
	f := fx.File(id, fx.Batch("b1", fx.Entry("E1", 22, 100, 1, "JANE DOE")))
	body, _ := json.Marshal(f)
	st, _ := fx.Do("POST", "/files/"+id, body)
	fx.Check(st == 200, "create file with one batch: %d", st)

	b2, _ := json.Marshal(fx.Batch("b2", fx.Entry("E2", 27, 250, 2, "JOHN ROE")))
	st, _ = fx.Do("POST", "/files/"+id+"/batches", b2)
	fx.Check(st == 200, "add a second batch: %d", st)

	st, _ = fx.Do("GET", "/files/"+id+"/contents", nil)
	fx.Check(st == 200, "file contents build: %d", st)
	for _, op := range []string{"segment", "flatten"} {
		st, _ = fx.Do("POST", "/files/"+id+"/"+op, "{}")
		fx.Check(st == 200, "%s the file: %d", op, st)
	}

	st, out := fx.Do("POST", "/files/"+id+"/reverse", `{"effectiveEntryDate":"2027-01-05T00:00:00Z"}`)
	fx.Check(st == 200, "reverse the file: %d %s", st, out)
}
