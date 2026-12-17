// Package events delivers PBX events to WebSocket clients and webhooks.
package events

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

type Event struct {
	Type string    `json:"type"`
	Time time.Time `json:"time"`
	Data any       `json:"data,omitempty"`
}

const (
	clientBacklog = 256
	// webhookBacklog is larger because a webhook takes a round trip per event:
	// a burst of calls must wait its turn instead of being lost.
	webhookBacklog = 10000
	dropLogEvery   = 10 * time.Second
)

type subscriber struct {
	name    string
	dropped int // events lost since the last log message
	logged  time.Time
}

type Bus struct {
	mu   sync.Mutex
	subs map[chan Event]*subscriber
}

func New() *Bus { return &Bus{subs: map[chan Event]*subscriber{}} }

// Publish never blocks: a subscriber that falls behind loses events, and the
// log says so.
func (b *Bus) Publish(typ string, data any) {
	e := Event{Type: typ, Time: time.Now().UTC(), Data: data}
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch, s := range b.subs {
		select {
		case ch <- e:
		default:
			s.dropped++
			if time.Since(s.logged) >= dropLogEvery {
				slog.Warn("events dropped: a subscriber is not keeping up", "subscriber", s.name, "dropped", s.dropped)
				s.dropped, s.logged = 0, time.Now()
			}
		}
	}
}

func (b *Bus) Subscribe() (<-chan Event, func()) {
	return b.subscribe("event client", clientBacklog)
}

func (b *Bus) subscribe(name string, backlog int) (<-chan Event, func()) {
	ch := make(chan Event, backlog)
	b.mu.Lock()
	b.subs[ch] = &subscriber{name: name}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		delete(b.subs, ch)
		b.mu.Unlock()
	}
}

// Webhook POSTs every event to url until ctx ends. With a secret, the body is
// signed: X-Engxip-Signature: sha256=<hex HMAC of body>.
func (b *Bus) Webhook(ctx context.Context, url, secret string) {
	ch, cancel := b.subscribe("webhook "+url, webhookBacklog)
	defer cancel()
	client := &http.Client{Timeout: 5 * time.Second}
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-ch:
			body, err := json.Marshal(e)
			if err != nil {
				continue
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
			if err != nil {
				slog.Error("webhook", "url", url, "err", err)
				return
			}
			req.Header.Set("Content-Type", "application/json")
			if secret != "" {
				m := hmac.New(sha256.New, []byte(secret))
				m.Write(body)
				req.Header.Set("X-Engxip-Signature", "sha256="+hex.EncodeToString(m.Sum(nil)))
			}
			res, err := client.Do(req)
			if err != nil {
				slog.Warn("webhook failed", "url", url, "event", e.Type, "err", err)
				continue
			}
			// Reading the reply lets the next event use the same connection.
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
			res.Body.Close()
			if res.StatusCode >= 300 {
				slog.Warn("webhook refused an event", "url", url, "event", e.Type, "status", res.Status)
			}
		}
	}
}
