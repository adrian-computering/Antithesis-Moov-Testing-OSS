// Driver for the moov-io/ach HTTP server workload.
//
// It builds ACH files, stores them in the server, adds and deletes batches,
// and runs the server's file operations (contents, JSON, merge, segment,
// flatten, balance, reverse) concurrently, checking each response against a
// model of what the server must hold.
package main

import (
	"fmt"
	"math"
	"os"
	"time"

	"github.com/antithesishq/antithesis-sdk-go/assert"
	"github.com/antithesishq/antithesis-sdk-go/lifecycle"
	"hegel.dev/go/hegel"
)

func waitFor(what string, ok func() error) {
	last := ""
	for {
		err := ok()
		if err == nil {
			fmt.Printf("ready: %s\n", what)
			return
		}
		if msg := err.Error(); msg != last {
			fmt.Printf("waiting for %s: %s\n", what, msg)
			last = msg
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func main() {
	waitFor("ach server /ping", func() error {
		r := do("GET", "/ping", nil)
		if r.Err != nil {
			return r.Err
		}
		if r.Status != 200 {
			return fmt.Errorf("status %d", r.Status)
		}
		return nil
	})
	lifecycle.SetupComplete(map[string]any{"ach_url": baseURL})

	waitFor("/workload-active", func() error {
		_, err := os.Stat("/workload-active")
		return err
	})
	assert.Reachable("the workload starts", nil)

	hegel.Workload(func(tc hegel.TestCase) {
		d := &driver{m: newModel(), seenMerged: map[string]bool{}}
		hegel.RunStateful(tc, d,
			hegel.WithConcurrency(),
			hegel.WithStatefulStepCount(math.MaxInt),
		)
	}, hegel.WithPhases(hegel.PhaseGenerate), hegel.SuppressHealthCheck(hegel.AllHealthChecks()...))
}
