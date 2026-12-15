// Finding: GET /files/{id}/contents answers 200 OK with an empty body when it
// fails, such as for a file that doesn't exist, instead of an error status.
//
//	ACH_URL=http://localhost:8080 go run ./contents-error-200
package main

import (
	"fmt"

	"achrepros/internal/fx"
)

func main() {
	missing := fmt.Sprintf("no-such-file-%d", fx.Nonce())
	st, body := fx.Do("GET", "/files/"+missing, nil)
	fx.Check(st == 404, "GET /files/%s: %d %q", missing, st, body)
	st, body = fx.Do("GET", "/files/"+missing+"/contents", nil)
	fx.Check(st >= 400, "GET /files/%s/contents: %d %q", missing, st, body)

	// The same for a file that exists but can't be built: a file with no batches.
	id := fmt.Sprintf("empty-%d", fx.Nonce())
	st, _ = fx.Do("POST", "/files/"+id, `{"fileHeader":{"immediateOrigin":"231380104","immediateDestination":"121042882","fileCreationDate":"261215","fileCreationTime":"1200","fileIDModifier":"A","immediateOriginName":"O","immediateDestinationName":"D"}}`)
	fmt.Printf("        create a file with no batches: %d\n", st)
	st, body = fx.Do("GET", "/files/"+id+"/contents", nil)
	fx.Check(st >= 400 || len(body) > 0, "GET /files/%s/contents: %d %q", id, st, body)
}
