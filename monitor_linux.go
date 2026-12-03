package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"sync"
	"time"
)

// journalctl keeps following while the views are paused. Drain only on the UI thread.
type journalBuffer struct {
	mu      sync.Mutex
	pending bytes.Buffer
}

func (b *journalBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.pending.Write(p)
}
func (b *journalBuffer) hasPendingLine() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.IndexByte(b.pending.Bytes(), '\n') >= 0
}
func (b *journalBuffer) drain(paused bool) string {
	if paused {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	// A pipe write can end in the middle of a UTF-8 character or journal entry.
	data := b.pending.Bytes()
	end := bytes.LastIndexByte(data, '\n') + 1
	return string(b.pending.Next(end))
}
func followJournal(ctx context.Context, b *journalBuffer) {
	cmd := exec.CommandContext(ctx, "journalctl", "-u", service, "--no-pager", "-o", "short-iso", "-n", "150", "--follow")
	cmd.Stdout = b
	cmd.Stderr = b
	err := cmd.Run()
	if ctx.Err() == nil {
		fmt.Fprintf(b, "\nJournal stream stopped: %v\n", err)
	}
}

const measurementHost = "https://speed.cloudflare.com"

var measurementHTTP = &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func transfer(ctx context.Context, method, url string, body io.Reader, limit int64) (int64, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Cache-Control", "no-cache")
	if method == "POST" {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	start := time.Now()
	resp, err := measurementHTTP.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return 0, 0, fmt.Errorf("HTTP %s", resp.Status)
	}
	n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, limit+1))
	if n > limit {
		return n, 0, fmt.Errorf("unexpected response size")
	}
	return n, time.Since(start), err
}
func internetStatus(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	_, _, err := transfer(ctx, "GET", measurementHost+"/__down?bytes=0", nil, 0)
	if err != nil {
		return "HTTPS probe failed (Cloudflare)"
	}
	return "Online (Cloudflare HTTPS)"
}

func speedTest(ctx context.Context, host string, report func(string)) error {
	report("Measuring HTTPS request time…")
	_, latency, err := transfer(ctx, "GET", host+"/__down?bytes=0", nil, 0)
	if err != nil {
		return err
	}
	report(fmt.Sprintf("HTTPS request: %d ms", latency.Milliseconds()))
	const down = 10_000_000
	const up = 5_000_000
	report("Downloading 10 MB…")
	n, d, err := transfer(ctx, "GET", host+"/__down?bytes=10000000", nil, down)
	if err != nil {
		return err
	}
	if n != down {
		return fmt.Errorf("incomplete download: %d of %d bytes", n, down)
	}
	report(fmt.Sprintf("Download: %.1f Mbit/s", float64(n)*8/1e6/d.Seconds()))
	report("Uploading 5 MB…")
	payload := make([]byte, up)
	if _, err = rand.Read(payload); err != nil {
		return err
	}
	_, d, err = transfer(ctx, "POST", host+"/__up", bytes.NewReader(payload), 64*1024)
	if err != nil {
		return err
	}
	report(fmt.Sprintf("Upload: %.1f Mbit/s", float64(up)*8/1e6/d.Seconds()))
	return nil
}
