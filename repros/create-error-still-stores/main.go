// Withdrawn finding (#5): openapi.yaml documents this behavior ("The service stores a
// File that fails validation, and the 400 response has the File ID so the File can be
// fixed with other calls"), so the BUG lines below show the API working as specified.
//
// Original report: POST /files/{id} can answer with an error status yet store the file.
// A client that retries the failed create then gets "already exists", and the
// half-parsed file is served by every other endpoint.
//
//	ACH_URL=http://localhost:8080 go run ./create-error-still-stores
package main

import (
	"encoding/json"
	"fmt"

	"achrepros/internal/fx"
	"github.com/moov-io/ach"
)

func main() {
	id := fmt.Sprintf("half-%d", fx.Nonce())
	// A file whose only entry has an invalid amount (zero on a non-prenote credit).
	f := fx.File(id, fx.Batch("b1", fx.Entry("E1", 22, 100, 1, "JANE DOE")))
	f.Batches[0].GetEntries()[0].Amount = 0
	body, _ := json.Marshal(f)
	st, out := fx.Do("POST", "/files/"+id, body)
	fx.Check(st >= 400, "create is rejected: %d error=%s", st, fx.ErrField(out))

	st, out = fx.Do("GET", "/files/"+id, nil)
	var got struct{ File *ach.File `json:"file"` }
	_ = json.Unmarshal(out, &got)
	fx.Check(st == 404, "the rejected file is not stored: GET /files/%s = %d (file present: %v)", id, st, got.File != nil)

	st, out = fx.Do("POST", "/files/"+id, body)
	fmt.Printf("        retrying the same create: %d error=%s\n", st, fx.ErrField(out))
}
