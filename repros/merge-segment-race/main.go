// Finding (#3, more read paths): POST /files/{id}/segment and POST /merge, run while
// a batch of the same file is added or deleted, also return another batch twice or
// leave it out. The batch-delete-race repro covers flatten, contents and JSON reads.
//
// Segment hits it within a few dozen reads. Merge rarely returns a wrong file (a few in
// 10,000 reads on a laptop, and only missing batches), but it is worse in kind: the
// service passes the repository's own *ach.File objects to ach.MergeFiles with no copy
// at all, and the merge often panics with "index out of range" in ach.(*outFile).add.
// net/http recovers the panic, so the server stays up, but the client's connection is
// closed with no response.
//
// One writer deletes the oldest batch and appends a new one. Readers check every batch
// stored before the read and not deleted until after it comes back exactly once.
//
//	ACH_URL=http://localhost:8080 go run ./merge-segment-race segment
//	ACH_URL=http://localhost:8080 go run ./merge-segment-race merge
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"achrepros/internal/fx"
	"github.com/moov-io/ach"
)

type state struct {
	mu             sync.Mutex
	clock          int64
	added, delSent map[string]int64
}

func (s *state) tick() int64 { s.mu.Lock(); defer s.mu.Unlock(); s.clock++; return s.clock }

// batch makes a one-entry batch. Every batch has its own trace number, so merge has
// no legitimate reason to combine or drop any of them.
func batch(n int) ach.Batcher {
	bid := fmt.Sprintf("b%d", n)
	return fx.Batch(bid, fx.Entry(bid, 22, 100, n+1, "PAYEE"))
}

var dropped atomic.Int64

// post is fx.Do without the panic: a closed connection counts as dropped.
func post(path, body string) (int, []byte) {
	res, err := http.Post(fx.URL+path, "application/json", bytes.NewReader([]byte(body)))
	if err != nil {
		if dropped.Add(1) == 1 {
			fmt.Printf("BUG     the server closed the connection with no response: %v\n", err)
		}
		return 0, nil
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, out
}

func read(op, id string) []*ach.File {
	var st int
	var out []byte
	var raws []json.RawMessage
	switch op {
	case "merge":
		st, out = post("/merge", fmt.Sprintf(`{"fileIDs":[%q]}`, id))
		var r struct{ Files []json.RawMessage }
		_ = json.Unmarshal(out, &r)
		raws = r.Files
	default:
		st, out = post("/files/"+id+"/segment", "{}")
		var r struct{ CreditFile, DebitFile json.RawMessage }
		_ = json.Unmarshal(out, &r)
		raws = []json.RawMessage{r.CreditFile, r.DebitFile}
	}
	if st != 200 {
		return nil
	}
	var files []*ach.File
	for _, raw := range raws {
		if len(raw) > 4 {
			if f, err := ach.FileFromJSONWith(raw, &ach.ValidateOpts{SkipAll: true}); err == nil {
				files = append(files, f)
			}
		}
	}
	return files
}

func main() {
	op := "segment"
	if len(os.Args) > 1 {
		op = os.Args[1]
	}
	id := fmt.Sprintf("race-%s-%d", op, fx.Nonce())
	st := &state{added: map[string]int64{}, delSent: map[string]int64{}}
	var order []string
	var batches []ach.Batcher
	for i := 0; i < 30; i++ {
		batches = append(batches, batch(i))
		order = append(order, fmt.Sprintf("b%d", i))
	}
	body, _ := json.Marshal(fx.File(id, batches...))
	if code, out := fx.Do("POST", "/files/"+id, body); code != 200 {
		panic(fmt.Sprintf("create: %d %s", code, out))
	}
	t0 := st.tick()
	for _, b := range order {
		st.added[b] = t0
	}

	var stop atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // writer
		defer wg.Done()
		for n := 30; !stop.Load(); n++ {
			b, _ := json.Marshal(batch(n))
			if code, _ := fx.Do("POST", "/files/"+id+"/batches", b); code == 200 {
				t := st.tick()
				st.mu.Lock()
				st.added[fmt.Sprintf("b%d", n)] = t
				st.mu.Unlock()
				order = append(order, fmt.Sprintf("b%d", n))
			}
			front := order[0]
			order = order[1:]
			t := st.tick()
			st.mu.Lock()
			st.delSent[front] = t
			st.mu.Unlock()
			fx.Do("DELETE", "/files/"+id+"/batches/"+front, nil)
		}
	}()

	var found, reads atomic.Int64
	deadline := time.Now().Add(90 * time.Second)
	for r := 0; r < 8; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() && time.Now().Before(deadline) {
				start := st.tick()
				files := read(op, id)
				end := st.tick()
				reads.Add(1)
				if files == nil {
					continue
				}
				counts := map[string]int{}
				for _, f := range files {
					for _, b := range f.Batches {
						for _, ed := range b.GetEntries() {
							counts[strings.TrimSpace(ed.IdentificationNumber)]++
						}
					}
				}
				var bad []string
				st.mu.Lock()
				for bid, at := range st.added {
					ds, deleting := st.delSent[bid]
					mustBe := at < start && (!deleting || ds > end)
					if c := counts[bid]; c > 1 || (mustBe && c == 0) {
						bad = append(bad, fmt.Sprintf("%s returned %d times", bid, c))
					}
				}
				st.mu.Unlock()
				if len(bad) > 0 && found.Add(1) <= 4 {
					fmt.Printf("BUG     %-7s read #%d: batches no one touched during the read: %v\n", op, reads.Load(), bad)
				}
				if found.Load() >= 4 {
					stop.Store(true)
				}
			}
		}()
	}
	time.AfterFunc(time.Until(deadline), func() { stop.Store(true) })
	wg.Wait()
	fmt.Printf("        %d wrong files and %d dropped connections in %d %s reads\n", found.Load(), dropped.Load(), reads.Load(), op)
	if found.Load() == 0 && dropped.Load() == 0 {
		fmt.Printf("OK      timing dependent: rerun\n")
	}
}
