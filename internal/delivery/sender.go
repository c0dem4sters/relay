package delivery

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"time"
)

// maxDrainBytes bounds how much of a response body we read and discard so the
// connection can be reused, without letting a hostile receiver stream us an
// unbounded body.
const maxDrainBytes = 64 << 10 // 64 KiB

// userAgent identifies relay's outgoing webhook requests to receivers.
const userAgent = "relay-worker/0.1"

// SendOutcome is the result of one HTTP attempt. StatusCode is 0 when no HTTP
// response was received (a transport error: dial refused, timeout, or an
// SSRF-blocked dial). Err is non-nil on any transport-level failure and nil once
// an HTTP status was received (even a non-2xx one -- the status carries that).
type SendOutcome struct {
	StatusCode int
	Err        error
	Duration   time.Duration
}

// Succeeded reports whether the attempt received a 2xx response.
func (o SendOutcome) Succeeded() bool {
	return o.Err == nil && o.StatusCode >= 200 && o.StatusCode < 300
}

// Sender performs the outgoing webhook POST behind the SSRF-guarded HTTP client.
// It is safe for concurrent use.
type Sender struct {
	client *http.Client
}

// NewSender builds a Sender whose HTTP client enforces policy on the resolved
// destination IP and bounds each request by timeout. A nil policy defaults to
// the production BlockPrivate guard (fail-safe).
func NewSender(timeout time.Duration, policy IPPolicy) *Sender {
	if policy == nil {
		policy = BlockPrivate
	}
	return &Sender{client: newGuardedClient(timeout, policy)}
}

// Send POSTs payload to url as application/json and reports the outcome. It never
// returns an error separately from the outcome: transport failures are captured
// in SendOutcome.Err so the caller has one uniform result to act on.
func (s *Sender) Send(ctx context.Context, url string, payload []byte) SendOutcome {
	start := time.Now()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return SendOutcome{Err: fmt.Errorf("build request: %w", err), Duration: time.Since(start)}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)

	resp, err := s.client.Do(req)
	if err != nil {
		return SendOutcome{Err: fmt.Errorf("do request: %w", err), Duration: time.Since(start)}
	}
	defer resp.Body.Close()
	// Drain a bounded amount so the keep-alive connection can be reused.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))

	return SendOutcome{StatusCode: resp.StatusCode, Duration: time.Since(start)}
}
