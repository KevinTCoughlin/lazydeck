package mcpapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

// cannedTransport answers every request with one fixed status and body,
// without a network listener, so a fuzz iteration costs microseconds.
type cannedTransport struct {
	status int
	body   io.Reader
}

func (c cannedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: c.status,
		Body:       io.NopCloser(c.body),
		Header:     http.Header{},
		Request:    req,
	}, nil
}

func cannedClient(status int, body io.Reader) *Client {
	c := New("http://127.0.0.1:1", "token")
	c.HTTP = &http.Client{Transport: cannedTransport{status: status, body: body}}
	return c
}

// FuzzResponse feeds arbitrary status codes and bodies to the decoders the
// MCP tools rely on: none may panic, an error status is always an
// *APIError carrying that status, and a raw error body is kept short.
func FuzzResponse(f *testing.F) {
	for _, seed := range []struct {
		status int
		body   string
	}{
		{200, `{"job":{"id":"j1","status":"succeeded"}}`},
		{200, `{"job":null}`},
		{200, `{"devices":[{"id":"deck","machine":"m"}]}`},
		{200, `{"games":"nope"}`},
		{200, ``},
		{200, `null`},
		{200, `[`},
		{404, `{"error":{"kind":"not-found","message":"no"}}`},
		{502, `<html>bad gateway</html>`},
		{500, strings.Repeat("é", 2000)},
		{301, `{"error":{}}`},
		{99, `{}`},
	} {
		f.Add(seed.status, []byte(seed.body))
	}
	f.Fuzz(func(t *testing.T, status int, body []byte) {
		if status < 100 || status > 999 {
			t.Skip("not an HTTP status code")
		}
		ctx := context.Background()
		calls := []func(c *Client) error{
			func(c *Client) error { _, err := c.Health(ctx); return err },
			func(c *Client) error { _, err := c.ListDevices(ctx); return err },
			func(c *Client) error { _, err := c.ListGames(ctx, "deck"); return err },
			func(c *Client) error { _, err := c.Launch(ctx, "deck", "game"); return err },
			func(c *Client) error { _, err := c.GetJob(ctx, "j1"); return err },
			func(c *Client) error { _, err := c.Discover(ctx, 1); return err },
		}
		for _, call := range calls {
			err := call(cannedClient(status, bytes.NewReader(body)))
			if status < 300 {
				continue
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("status %d: err = %v, want *APIError", status, err)
			}
			if apiErr.Status != status {
				t.Fatalf("APIError.Status = %d, want %d", apiErr.Status, status)
			}
			if apiErr.Kind == "unknown" {
				if len(apiErr.Message) > maxErrorMessageBytes+len("... (truncated)") {
					t.Fatalf("raw error message is %d bytes", len(apiErr.Message))
				}
				if utf8.Valid(body) && !utf8.ValidString(apiErr.Message) {
					t.Fatalf("truncation split a UTF-8 sequence: %q", apiErr.Message)
				}
			}
		}
	})
}

// endless is a body that never ends.
type endless struct{}

func (endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

func TestOversizedResponseIsAnError(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusBadGateway} {
		_, err := cannedClient(status, endless{}).Health(context.Background())
		if err == nil || !strings.Contains(err.Error(), "larger than") {
			t.Fatalf("status %d: err = %v, want a size-limit error", status, err)
		}
	}
}

func TestLongNonEnvelopeErrorIsTruncated(t *testing.T) {
	body := strings.Repeat("x", maxErrorMessageBytes-1) + "é" + strings.Repeat("y", 4000)
	_, err := cannedClient(http.StatusBadGateway, strings.NewReader(body)).Health(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want *APIError", err)
	}
	want := strings.Repeat("x", maxErrorMessageBytes-1) + "... (truncated)"
	if apiErr.Message != want {
		t.Fatalf("Message = %q (%d bytes), want %d bytes ending in the marker", apiErr.Message[:40], len(apiErr.Message), len(want))
	}
}
