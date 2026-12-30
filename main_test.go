package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jayhemnani9910/voxt/transcribe"
)

func TestFailureMessage(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"bad key", &transcribe.APIError{StatusCode: 401, Message: "Invalid API Key"}, "rejected the API key"},
		{"rate limit after retries", fmt.Errorf("network error: %w", fmt.Errorf("failed after 3 retries: %w", &transcribe.APIError{StatusCode: 429, Message: "rate limited"})), "in a minute"},
		{"hourly limit", &transcribe.APIError{StatusCode: 429, RetryAfter: 340 * time.Second}, "in 6 minutes"},
		{"server error", &transcribe.APIError{StatusCode: 500, Message: "oops"}, "error (500)"},
		{"timeout", fmt.Errorf("network error: %w", context.DeadlineExceeded), "in time"},
		{"offline", fmt.Errorf("network error: %w", &net.OpError{Op: "dial", Err: errors.New("no route to host")}), "Can't reach Groq"},
		{"no internet, connecting", &url.Error{Op: "Post", URL: "https://api.groq.com", Err: &net.OpError{Op: "dial", Err: os.ErrDeadlineExceeded}}, "Can't reach Groq"},
		{"no internet, name lookup", &net.OpError{Op: "dial", Err: &net.DNSError{Err: "i/o timeout", IsTimeout: true}}, "Can't reach Groq"},
		{"slow answer", &net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}, "in time"},
		{"bad request", &transcribe.APIError{StatusCode: 413, Message: "file too large"}, "file too large"},
		{"bad certificate", fmt.Errorf("network error: %w", &url.Error{Op: "Post", URL: "https://api.groq.com", Err: errors.New("x509: certificate signed by unknown authority")}), "certificate"},
		{"other", errors.New("audio file is too large"), "too large"},
	}
	for _, tt := range tests {
		if got := failureMessage(tt.err); !strings.Contains(got, tt.want) {
			t.Errorf("%s: got %q, want it to mention %q", tt.name, got, tt.want)
		}
	}
}
