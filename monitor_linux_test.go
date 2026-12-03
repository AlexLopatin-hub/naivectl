package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestJournalPause(t *testing.T) {
	var buf journalBuffer
	fmt.Fprint(&buf, "first\npart")
	if got := buf.drain(false); got != "first\n" {
		t.Fatal(got)
	}
	fmt.Fprint(&buf, "ial\n")
	var expected strings.Builder
	expected.WriteString("partial\n")
	for i := range 400 {
		fmt.Fprintln(&buf, i)
		fmt.Fprintln(&expected, i)
	}
	if buf.drain(true) != "" {
		t.Fatal("paused journal advanced")
	}
	if buf.drain(false) != expected.String() || buf.drain(false) != "" {
		t.Fatal("missing or duplicate backlog")
	}
}

func TestSpeedTest(t *testing.T) {
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		if r.Method == "POST" {
			n, _ := io.Copy(io.Discard, r.Body)
			if n != 5_000_000 {
				t.Error(n)
			}
		}
		if r.URL.Query().Get("bytes") == "10000000" {
			io.WriteString(w, strings.Repeat("a", 10_000_000))
		}
	}))
	defer server.Close()
	var log []string
	if err := speedTest(context.Background(), server.URL, func(s string) { log = append(log, s) }); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "GET /__down?bytes=0,GET /__down?bytes=10000000,POST /__up" || !strings.Contains(strings.Join(log, "\n"), "Upload:") {
		t.Fatal(calls, log)
	}
}
