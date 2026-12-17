package events

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A burst of calls must not lose events to a receiver that takes its time.
func TestWebhookKeepsABurst(t *testing.T) {
	const events = 2000
	var got atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		time.Sleep(100 * time.Microsecond)
		got.Add(1)
	}))
	defer srv.Close()

	b := New()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Webhook(ctx, srv.URL, "")
	for { // wait until the webhook listens
		b.mu.Lock()
		n := len(b.subs)
		b.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}

	for range events {
		b.Publish("call.ended", nil)
	}
	for deadline := time.Now().Add(20 * time.Second); got.Load() < events; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("webhook received %d of %d events", got.Load(), events)
		}
	}
}

func TestDroppedEventsAreLogged(t *testing.T) {
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(old)

	b := New()
	_, cancel := b.Subscribe() // nobody reads
	defer cancel()
	for range clientBacklog + 5 {
		b.Publish("call.started", nil)
	}
	if n := strings.Count(log.String(), "events dropped"); n != 1 {
		t.Fatalf("want one warning, got %d: %s", n, log.String())
	}
}
