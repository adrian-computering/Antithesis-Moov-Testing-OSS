package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

var baseURL = func() string {
	if v := os.Getenv("ACH_URL"); v != "" {
		return v
	}
	return "http://ach:8080"
}()

var httpClient = &http.Client{Timeout: 10 * time.Second}

type resp struct {
	Status int
	Body   []byte
	Err    error // transport error: outcome unknown
}

func (r resp) String() string {
	if r.Err != nil {
		return "transport error: " + r.Err.Error()
	}
	b := r.Body
	if len(b) > 600 {
		b = b[:600]
	}
	return fmt.Sprintf("%d %s", r.Status, b)
}

func do(method, path string, body any, headers ...string) resp {
	var rdr io.Reader
	switch v := body.(type) {
	case nil:
	case []byte:
		rdr = bytes.NewReader(v)
	case string:
		rdr = bytes.NewReader([]byte(v))
	default:
		bs, err := json.Marshal(v)
		if err != nil {
			return resp{Err: err}
		}
		rdr = bytes.NewReader(bs)
	}
	req, err := http.NewRequest(method, baseURL+path, rdr)
	if err != nil {
		return resp{Err: err}
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return resp{Err: err}
	}
	defer res.Body.Close()
	bs, err := io.ReadAll(res.Body)
	if err != nil {
		return resp{Status: res.StatusCode, Err: err}
	}
	return resp{Status: res.StatusCode, Body: bs}
}
