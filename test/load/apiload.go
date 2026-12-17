package main

// The other users of a PBX while it carries calls: REST clients, event
// subscribers, a webhook receiver, and applications attached to calls.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// feed counts the events one consumer received.
type feed struct{ all, started, ended atomic.Int64 }

func (f *feed) count(body []byte) (string, string) {
	var e struct {
		Type string         `json:"type"`
		Data map[string]any `json:"data"`
	}
	if json.Unmarshal(body, &e) != nil {
		return "", ""
	}
	f.all.Add(1)
	switch e.Type {
	case "call.started":
		f.started.Add(1)
	case "call.ended":
		f.ended.Add(1)
	}
	id, _ := e.Data["call_id"].(string)
	return e.Type, id
}

// subscribe reads the event WebSocket until ctx ends. onEvent may be nil.
func (s *system) subscribe(ctx context.Context, f *feed, onEvent func(typ, callID string)) error {
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(s.api, "http")+"/api/v1/events?key="+apiKey, nil)
	if err != nil {
		return fmt.Errorf("event WebSocket: %w", err)
	}
	ws.SetReadLimit(1 << 20)
	go func() {
		defer ws.CloseNow()
		for {
			_, body, err := ws.Read(ctx)
			if err != nil {
				return
			}
			typ, id := f.count(body)
			if onEvent != nil {
				onEvent(typ, id)
			}
		}
	}()
	return nil
}

// echo is an application on one call: it sends the caller's audio back, so the
// measured delay is the whole way to an application and home again.
func (s *system) echo(ctx context.Context, callID string, failed func(string)) {
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(s.api, "http")+"/api/v1/calls/"+callID+
		"/media?key="+apiKey+"&send_rate=8000&recv_rate=8000", nil)
	if err != nil {
		failed("application: " + err.Error())
		return
	}
	defer ws.CloseNow()
	for {
		typ, data, err := ws.Read(ctx)
		if err != nil {
			return
		}
		if typ == websocket.MessageBinary && ws.Write(ctx, typ, data) != nil {
			return
		}
	}
}

type operation struct {
	mu     sync.Mutex
	times  []time.Duration
	errors int
	bytes  int64
}

type apiStats struct {
	ops   map[string]*operation
	names []string
}

func newAPIStats() *apiStats {
	a := &apiStats{ops: map[string]*operation{}, names: []string{"list calls", "read extension", "history", "registrations", "change extension"}}
	for _, n := range a.names {
		a.ops[n] = &operation{}
	}
	return a
}

func (a *apiStats) do(s *system, client *http.Client, name, method, path, body string) {
	op := a.ops[name]
	start := time.Now()
	req, err := http.NewRequest(method, s.api+path, strings.NewReader(body))
	var n int64
	if err == nil {
		req.Header.Set("Authorization", "Bearer "+apiKey)
		var res *http.Response
		if res, err = client.Do(req); err == nil {
			n, err = io.Copy(io.Discard, res.Body)
			res.Body.Close()
			if err == nil && res.StatusCode >= 300 {
				err = fmt.Errorf("status %d", res.StatusCode)
			}
		}
	}
	op.mu.Lock()
	defer op.mu.Unlock()
	op.times = append(op.times, time.Since(start))
	op.bytes += n
	if err != nil {
		op.errors++
	}
}

// run reads from n clients without pause and changes an extension twice a
// second, for d.
func (a *apiStats) run(s *system, n, extensions int, d time.Duration) {
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: n + 1}}
	deadline := time.Now().Add(d)
	var wg sync.WaitGroup
	for w := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := w; time.Now().Before(deadline); i++ {
				switch i % 4 {
				case 0:
					a.do(s, client, "list calls", "GET", "/api/v1/calls", "")
				case 1:
					a.do(s, client, "read extension", "GET", "/api/v1/extensions/"+extensionNumber(i%extensions), "")
				case 2:
					a.do(s, client, "history", "GET", "/api/v1/history", "")
				case 3:
					a.do(s, client, "registrations", "GET", "/api/v1/registrations", "")
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; time.Now().Before(deadline); i++ {
			// The last extension: no call is placed with it often enough to mind.
			a.do(s, client, "change extension", "PUT", "/api/v1/extensions/"+extensionNumber(extensions-1),
				fmt.Sprintf(`{"name":"changed %d","allow_outbound":true,"ring_timeout":30}`, i))
			time.Sleep(500 * time.Millisecond)
		}
	}()
	wg.Wait()
}

func (a *apiStats) lines(d time.Duration) []string {
	var out []string
	for _, n := range a.names {
		op := a.ops[n]
		op.mu.Lock()
		if len(op.times) > 0 {
			out = append(out, fmt.Sprintf("API %s: %.0f requests/s, p50 %.1f ms, p99 %.1f ms, %d errors, %.0f KB each", n,
				float64(len(op.times))/d.Seconds(), quantile(op.times, 0.5), quantile(op.times, 0.99), op.errors,
				float64(op.bytes)/float64(len(op.times))/1000))
		}
		op.times, op.errors, op.bytes = nil, 0, 0
		op.mu.Unlock()
	}
	return out
}
