package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWebhookFormatsDiscordPayload(t *testing.T) {
	// Discord/Slack detection is host-based (see isDiscordWebhook), so it
	// can't be exercised end-to-end against an httptest server (whose host
	// is 127.0.0.1); this checks the payload building directly instead.
	// The generic (non-Discord/Slack) path is covered end-to-end by
	// TestWebhookSendFormatsGenericPayload below.
	w := &Webhook{URL: "https://discord.com/api/webhooks/123/abc"}
	payload, ok := w.payload(Event{DeviceID: "deck-1", Operation: "deploy", Succeeded: true}).(discordPayload)
	if !ok {
		t.Fatalf("payload = %#v, want discordPayload", payload)
	}
	if payload.Content == "" {
		t.Fatalf("expected non-empty Discord content field")
	}
}

func TestWebhookSendFormatsGenericPayload(t *testing.T) {
	var gotBody Event
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decoding request body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	w := NewWebhook(srv.URL)
	ev := Event{DeviceID: "deck-1", Operation: "logs-sync", Succeeded: false, Message: "ssh timed out"}
	if err := w.Send(context.Background(), ev); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if gotBody.DeviceID != ev.DeviceID || gotBody.Message != ev.Message {
		t.Fatalf("gotBody = %#v, want fields from %#v", gotBody, ev)
	}
}

func TestWebhookSendTransportErrorDoesNotLeakURL(t *testing.T) {
	// A webhook URL is a bearer credential (the token is embedded in the
	// path), so a transport failure — which net/http wraps in *url.Error
	// carrying the full request URL — must not surface that URL in the
	// error Send returns, since callers log it.
	const secret = "T000/B111/super-secret-token"
	w := NewWebhook("http://127.0.0.1:1/" + secret) // nothing listens on port 1: guaranteed connection refused
	err := w.Send(context.Background(), Event{})
	if err == nil {
		t.Fatal("expected a transport error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked the webhook URL/secret: %v", err)
	}
}

func TestWebhookSendWithNilHTTPClientUsesDefault(t *testing.T) {
	// A Webhook constructed directly (rather than via NewWebhook) has a
	// nil HTTPClient; Send must fall back to a default client instead of
	// panicking on HTTPClient.Do.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	w := &Webhook{URL: srv.URL}
	if err := w.Send(context.Background(), Event{}); err != nil {
		t.Fatalf("Send: %v", err)
	}
}

func TestWebhookSendNonSuccessStatusIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	w := NewWebhook(srv.URL)
	err := w.Send(context.Background(), Event{})
	if err == nil {
		t.Fatal("expected an error for a 500 response")
	}
}

func TestPayloadDetection(t *testing.T) {
	cases := []struct {
		url  string
		want string
	}{
		{"https://discord.com/api/webhooks/1/token", "discord"},
		{"https://discordapp.com/api/webhooks/1/token", "discord"},
		// "Copy Webhook URL" in Discord's Canary and PTB clients yields
		// these hosts; they take the same payload schema.
		{"https://canary.discord.com/api/webhooks/1/token", "discord"},
		{"https://ptb.discord.com/api/webhooks/1/token", "discord"},
		{"https://canary.discordapp.com/api/webhooks/1/token", "discord"},
		{"https://evil.discord.com.example.com/api/webhooks/1/token", "generic"},
		{"https://hooks.slack.com/services/T/B/X", "slack"},
		{"https://example.com/hook", "generic"},
		// A non-Discord/Slack host whose path/query merely contains the
		// detection substrings must not be misdetected as the real thing.
		{"https://example.com/discord.com/api/webhooks/1/token", "generic"},
		{"https://example.com/hook?x=hooks.slack.com", "generic"},
		// A path that merely starts with "/api/webhooks" but isn't
		// followed by a "/" (e.g. a typo'd or unrelated endpoint) must
		// not be misdetected as a real Discord webhook.
		{"https://discord.com/api/webhooksX/1/token", "generic"},
	}
	for _, tc := range cases {
		w := &Webhook{URL: tc.url}
		payload := w.payload(Event{DeviceID: "d", Operation: "deploy", Succeeded: true})
		switch tc.want {
		case "discord":
			if _, ok := payload.(discordPayload); !ok {
				t.Errorf("%s: payload = %T, want discordPayload", tc.url, payload)
			}
		case "slack":
			if _, ok := payload.(slackPayload); !ok {
				t.Errorf("%s: payload = %T, want slackPayload", tc.url, payload)
			}
		case "generic":
			if _, ok := payload.(Event); !ok {
				t.Errorf("%s: payload = %T, want Event", tc.url, payload)
			}
		}
	}
}

func TestFanoutReturnsFirstErrorButSendsToAll(t *testing.T) {
	var calls atomic.Int32
	okSender := senderFunc(func(ctx context.Context, ev Event) error {
		calls.Add(1)
		return nil
	})
	failSender := senderFunc(func(ctx context.Context, ev Event) error {
		calls.Add(1)
		return errors.New("unreachable")
	})

	f := Fanout{okSender, failSender, okSender}
	err := f.Send(context.Background(), Event{})
	if err == nil {
		t.Fatal("expected an error from the failing sender")
	}
	if n := calls.Load(); n != 3 {
		t.Fatalf("calls = %d, want 3 (fanout must not short-circuit)", n)
	}
}

// One webhook that never answers must not cost the others their
// notification. Senders share the caller's deadline, so sending in turn let
// a hung first endpoint use it all up and every later one failed at once.
func TestFanoutHungWebhookDoesNotStarveOthers(t *testing.T) {
	hung := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // so the server notices the client giving up
		<-r.Context().Done()
	}))
	defer hung.Close()
	delivered := make(chan struct{}, 1)
	healthy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		delivered <- struct{}{}
	}))
	defer healthy.Close()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err := Fanout{NewWebhook(hung.URL), NewWebhook(healthy.URL)}.Send(ctx, Event{Operation: "deploy"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the hung webhook's deadline error", err)
	}
	select {
	case <-delivered:
	default:
		t.Error("the healthy webhook got nothing because another one hung")
	}
}

type senderFunc func(ctx context.Context, ev Event) error

func (f senderFunc) Send(ctx context.Context, ev Event) error { return f(ctx, ev) }

// A job's message can carry error text from the device. On Discord it must
// not be able to ping anyone, and a long one must not get the whole
// notification rejected; on Slack, markup in it must be escaped.
func TestWebhookPayloadsNeutraliseMessageText(t *testing.T) {
	ev := Event{DeviceID: "deck-1", Operation: "deploy", Message: "@everyone <!channel> " + strings.Repeat("x", 3000)}

	d := (&Webhook{URL: "https://discord.com/api/webhooks/1/a"}).payload(ev).(discordPayload)
	body, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"allowed_mentions":{"parse":[]}`) {
		t.Errorf("discord payload allows mentions: %s", body[:120])
	}
	if n := len([]rune(d.Content)); n > discordMaxContent {
		t.Errorf("discord content is %d runes, limit %d", n, discordMaxContent)
	}

	s := (&Webhook{URL: "https://hooks.slack.com/services/T/B/X"}).payload(ev).(slackPayload)
	if strings.Contains(s.Text, "<!channel>") || !strings.Contains(s.Text, "&lt;!channel&gt;") {
		t.Errorf("slack text not escaped: %.80s", s.Text)
	}
}
