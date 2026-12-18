// Finding: POST /merge changes the stored files it merges.
//
// Cause: the service passes the repository's own *ach.File objects to ach.MergeFiles
// (server/service.go, MergeFiles), with no copy, and the merged files share their
// *EntryDetail objects with them. Building the merged files rewrites fields of those
// shared entries (lineNumber here), so the stored source files change. The same
// aliasing was fixed for other service methods in moov-io/ach#1722 and for
// File.SegmentFile in moov-io/ach#2035. The write is also a data race with readers.
//
//	ACH_URL=http://localhost:8080 go run ./merge-changes-inputs
package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"

	"achrepros/internal/fx"
	"github.com/moov-io/ach"
)

func stored(id string) map[string]any {
	_, out := fx.Do("GET", "/files/"+id, nil)
	var r struct{ File map[string]any }
	_ = json.Unmarshal(out, &r)
	return r.File
}

// diff lists the JSON paths whose values differ.
func diff(a, b any, path string, out *[]string) {
	switch av := a.(type) {
	case map[string]any:
		bv, _ := b.(map[string]any)
		keys := []string{}
		for k := range av {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			diff(av[k], bv[k], path+"."+k, out)
		}
	case []any:
		bv, _ := b.([]any)
		for i := range av {
			if i < len(bv) {
				diff(av[i], bv[i], fmt.Sprintf("%s[%d]", path, i), out)
			}
		}
	default:
		if !reflect.DeepEqual(a, b) {
			*out = append(*out, fmt.Sprintf("%s: %v -> %v", path, a, b))
		}
	}
}

func main() {
	n := fx.Nonce()
	var ids []string
	for i, name := range []string{"a", "b"} {
		id := fmt.Sprintf("mergein-%s-%d", name, n)
		f := fx.File(id,
			fx.Batch("b1", fx.Entry(fmt.Sprintf("E%d1", i), 22, 100, 1, "JANE DOE"), fx.Entry(fmt.Sprintf("E%d2", i), 22, 200, 2, "JOHN ROE")),
			fx.Batch("b2", fx.Entry(fmt.Sprintf("E%d3", i), 22, 300, 3, "MARY MAJOR")))
		body, _ := json.Marshal(f)
		if st, out := fx.Do("POST", "/files/"+id, body); st != 200 {
			panic(fmt.Sprintf("create: %d %s", st, out))
		}
		ids = append(ids, id)
	}
	before := []map[string]any{stored(ids[0]), stored(ids[1])}
	req, _ := json.Marshal(map[string]any{"fileIDs": ids, "conditions": ach.Conditions{MaxLines: 12}})
	st, _ := fx.Do("POST", "/merge", req)
	fmt.Printf("        merge with maxLines 12: %d\n", st)
	for i, id := range ids {
		var changes []string
		diff(before[i], stored(id), "file", &changes)
		fx.Check(len(changes) == 0, "merging leaves stored file %s unchanged: %d fields changed", id, len(changes))
		for _, c := range changes {
			fmt.Printf("        %s\n", c)
		}
	}
}
