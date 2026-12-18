// Finding (#2, wider scope): every file the server builds from a stored file skips
// batch and entry validation, so GET /files/{id}/contents serves, as 200, a file
// that GET /files/{id}/validate rejects.
//
// Cause: cloneFile (server/service.go) parses with ValidateOpts{SkipAll: true} and then
// restores the options with File.SetValidation, which resets the file and its header
// only. Every cloned batch keeps SkipAll, so the writer's file.Validate() skips it.
//
// The create API stores files that fail validation (documented in openapi.yaml), so
// such a file is easy to get into the store.
//
//	ACH_URL=http://localhost:8080 go run ./contents-serves-invalid-file
package main

import (
	"bytes"
	"encoding/json"
	"fmt"

	"achrepros/internal/fx"
	"github.com/moov-io/ach"
)

func main() {
	id := fmt.Sprintf("invalid-%d", fx.Nonce())
	f := fx.File(id, fx.Batch("b1", fx.Entry("E1", 22, 100, 1, "JANE DOE")))
	f.Batches[0].GetEntries()[0].Amount = 0 // zero amount on a non-prenote credit: invalid
	body, _ := json.Marshal(f)
	st, out := fx.Do("POST", "/files/"+id, body)
	fmt.Printf("        create (stored even though invalid, as documented): %d error=%s\n", st, fx.ErrField(out))

	st, out = fx.Do("GET", "/files/"+id+"/validate", nil)
	fmt.Printf("        validate: %d error=%s\n", st, fx.ErrField(out))

	st, txt := fx.Do("GET", "/files/"+id+"/contents", nil)
	_, err := ach.NewReader(bytes.NewReader(txt)).Read()
	fx.Check(st >= 400, "contents of a file that fails validation is refused: %d, %d bytes", st, len(txt))
	fx.Check(err == nil, "served contents pass the library's default validation: %v", err)
}
