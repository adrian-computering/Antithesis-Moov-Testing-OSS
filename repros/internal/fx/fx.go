// Package fx holds fixtures and an HTTP helper shared by the repros.
package fx

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/moov-io/ach"
)

var URL = func() string {
	if v := os.Getenv("ACH_URL"); v != "" {
		return v
	}
	return "http://localhost:8080"
}()

// Do sends a request and returns the status and body.
func Do(method, path string, body any) (int, []byte) {
	var rdr io.Reader
	switch v := body.(type) {
	case nil:
	case []byte:
		rdr = bytes.NewReader(v)
	case string:
		rdr = bytes.NewReader([]byte(v))
	default:
		bs, _ := json.Marshal(v)
		rdr = bytes.NewReader(bs)
	}
	req, _ := http.NewRequest(method, URL+path, rdr)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	defer res.Body.Close()
	bs, _ := io.ReadAll(res.Body)
	return res.StatusCode, bs
}

// Entry makes a PPD entry with a unique identification number.
func Entry(id string, code, amount int, seq int, name string) *ach.EntryDetail {
	ed := ach.NewEntryDetail()
	ed.TransactionCode = code
	ed.SetRDFI("121042882")
	ed.DFIAccountNumber = "12345"
	ed.Amount = amount
	ed.IdentificationNumber = id
	ed.IndividualName = name
	ed.SetTraceNumber("23138010", seq)
	ed.Category = ach.CategoryForward
	return ed
}

// Batch makes a built PPD batch with the given ID and entries.
func Batch(id string, entries ...*ach.EntryDetail) ach.Batcher {
	bh := ach.NewBatchHeader()
	bh.ID = id
	bh.ServiceClassCode = ach.MixedDebitsAndCredits
	bh.CompanyName = "ACME CORP"
	bh.CompanyIdentification = "1234567890"
	bh.StandardEntryClassCode = ach.PPD
	bh.CompanyEntryDescription = "PAYROLL"
	bh.EffectiveEntryDate = "261216"
	bh.ODFIIdentification = "23138010"
	b, err := ach.NewBatch(bh)
	if err != nil {
		panic(err)
	}
	b.SetID(id)
	for _, e := range entries {
		b.AddEntry(e)
	}
	if err := b.Create(); err != nil {
		panic(err)
	}
	return b
}

// File makes a built file with the given batches.
func File(id string, batches ...ach.Batcher) *ach.File {
	f := ach.NewFile()
	f.ID = id
	f.Header = ach.NewFileHeader()
	f.Header.ID = id
	f.Header.ImmediateOrigin = "231380104"
	f.Header.ImmediateDestination = "121042882"
	f.Header.ImmediateOriginName = "ORIGIN BANK"
	f.Header.ImmediateDestinationName = "DEST BANK"
	f.Header.FileCreationDate = "261215"
	f.Header.FileCreationTime = "1200"
	f.Header.FileIDModifier = "A"
	for _, b := range batches {
		f.AddBatch(b)
	}
	if err := f.Create(); err != nil {
		panic(err)
	}
	return f
}

func Check(cond bool, format string, args ...any) {
	if cond {
		fmt.Printf("OK      "+format+"\n", args...)
	} else {
		fmt.Printf("BUG     "+format+"\n", args...)
	}
}

// Nonce makes IDs unique across runs against one server.
func Nonce() int64 { return time.Now().UnixNano() % 1_000_000_000 }

// ErrField returns the "error" field of a JSON response.
func ErrField(body []byte) string {
	var r struct {
		Error any `json:"error"`
	}
	_ = json.Unmarshal(body, &r)
	return fmt.Sprint(r.Error)
}
