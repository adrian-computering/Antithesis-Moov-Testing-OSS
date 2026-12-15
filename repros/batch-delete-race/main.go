// Finding: reads of a stored file that run while one of its batches is deleted
// can return another batch twice, or drop one, though neither was touched.
//
// Cause: the in-memory repository hands out its *ach.File, and DeleteBatch
// removes the batch with an in-place append(file.Batches[:i], file.Batches[i+1:]...)
// under the repository lock, while readers (GET /files/{id}, /contents,
// /flatten, /segment, /balance, /merge, ...) walk file.Batches without it.
//
// The repro keeps a file of 30 batches. A writer repeatedly deletes the first
// batch, which shifts every later batch left, and appends a new one. Readers
// flatten the file and check every batch that was stored before the read and
// not deleted until after it comes back exactly once.
//
//	ACH_URL=http://localhost:8080 go run ./batch-delete-race
package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"achrepros/internal/fx"
	"github.com/moov-io/ach"
)

type state struct {
	mu      sync.Mutex
	clock   int64
	added   map[string]int64 // acked tick
	delSent map[string]int64
}

func (s *state) tick() int64 { s.mu.Lock(); defer s.mu.Unlock(); s.clock++; return s.clock }

func main() {
	id := fmt.Sprintf("race-%d", fx.Nonce())
	st := &state{added: map[string]int64{}, delSent: map[string]int64{}}
	var order []string
	var batches []ach.Batcher
	for i := 0; i < 30; i++ {
		bid := fmt.Sprintf("b%d", i)
		batches = append(batches, fx.Batch(bid, fx.Entry("E"+bid, 22, 100, 1, "PAYEE")))
		order = append(order, bid)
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
			bid := fmt.Sprintf("b%d", n)
			b, _ := json.Marshal(fx.Batch(bid, fx.Entry("E"+bid, 22, 100, 1, "PAYEE")))
			if code, _ := fx.Do("POST", "/files/"+id+"/batches", b); code == 200 {
				t := st.tick()
				st.mu.Lock()
				st.added[bid] = t
				st.mu.Unlock()
				order = append(order, bid)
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
		go func(r int) {
			defer wg.Done()
			ops := []string{"flatten", "contents", "json"}
			for i := 0; !stop.Load() && time.Now().Before(deadline); i++ {
				op := ops[(r+i)%len(ops)]
				start := st.tick()
				f := read(id, op)
				end := st.tick()
				reads.Add(1)
				if f == nil {
					continue
				}
				counts := map[string]int{}
				for _, b := range f.Batches {
					for _, ed := range b.GetEntries() {
						counts[strings.TrimPrefix(strings.TrimSpace(ed.IdentificationNumber), "E")]++
					}
				}
				var bad []string
				st.mu.Lock()
				for bid, at := range st.added {
					ds, deleting := st.delSent[bid]
					mustBe := at < start && (!deleting || ds > end)
					c := counts[bid]
					if c > 1 || (mustBe && c == 0) {
						bad = append(bad, fmt.Sprintf("%s returned %d times", bid, c))
					}
				}
				st.mu.Unlock()
				if len(bad) > 0 && found.Add(1) <= 5 {
					fmt.Printf("BUG     %-8s read #%d: batches no one touched during the read: %v\n", op, reads.Load(), bad)
				}
				if found.Load() >= 5 {
					stop.Store(true)
				}
			}
		}(r)
	}
	time.AfterFunc(time.Until(deadline), func() { stop.Store(true) })
	wg.Wait()
	if found.Load() == 0 {
		fmt.Printf("OK      no wrong read in %d reads (timing dependent: rerun)\n", reads.Load())
	}
}

func read(id, op string) *ach.File {
	switch op {
	case "flatten":
		code, out := fx.Do("POST", "/files/"+id+"/flatten", nil)
		if code != 200 {
			return nil
		}
		var r struct{ File json.RawMessage }
		_ = json.Unmarshal(out, &r)
		f, _ := ach.FileFromJSONWith(r.File, &ach.ValidateOpts{SkipAll: true})
		return f
	case "json":
		code, out := fx.Do("GET", "/files/"+id, nil)
		if code != 200 {
			return nil
		}
		var r struct {
			File json.RawMessage `json:"file"`
		}
		_ = json.Unmarshal(out, &r)
		f, _ := ach.FileFromJSONWith(r.File, &ach.ValidateOpts{SkipAll: true})
		return f
	default:
		code, out := fx.Do("GET", "/files/"+id+"/contents", nil)
		if code != 200 || len(out) == 0 {
			return nil
		}
		f, err := ach.NewReader(strings.NewReader(string(out))).Read()
		if err != nil {
			fmt.Printf("BUG     contents read: served file doesn't parse: %v\n", err)
			return nil
		}
		return &f
	}
}
