// Package api is the integration surface: REST, the event stream and the
// per-call audio WebSocket. See api/openapi.yaml and docs/integration.md.
package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"slices"
	"strings"

	"engxip/internal/pbx"
	"engxip/internal/store"
	"engxip/internal/trace"
)

type server struct {
	p   *pbx.PBX
	key string
}

var errNotFound = errors.New("not found")
var errExists = errors.New("already exists")

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v) // the client may have gone away
}

func writeError(w http.ResponseWriter, err error) {
	code := http.StatusBadRequest
	switch {
	case errors.Is(err, errNotFound):
		code = http.StatusNotFound
	case errors.Is(err, errExists):
		code = http.StatusConflict
	}
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func (s *server) auth(h http.HandlerFunc) http.HandlerFunc {
	return s.authLimit(1<<20, h)
}

// authLimit checks the API key and caps the size of the request body.
func (s *server) authLimit(maxBody int64, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		// Browsers cannot set headers on WebSockets or <audio> elements.
		if !ok {
			key = r.URL.Query().Get("key")
		}
		if subtle.ConstantTimeCompare([]byte(key), []byte(s.key)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing or wrong API key"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		h(w, r)
	}
}

// resource wires CRUD routes for one kind of stored object.
func resource[T any](s *server, mux *http.ServeMux, path string,
	table func(*store.Data) map[string]T,
	id func(*T) *string,
	prepare func(item *T, old *T) error,
	public func(T) T,
) {
	get := func() map[string]T {
		d := s.p.Store.Snapshot()
		return table(&d)
	}
	mux.HandleFunc("GET /api/v1/"+path, s.auth(func(w http.ResponseWriter, _ *http.Request) {
		m := get()
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		out := []T{}
		for _, k := range keys {
			out = append(out, public(m[k]))
		}
		writeJSON(w, 200, out)
	}))
	mux.HandleFunc("GET /api/v1/"+path+"/{id}", s.auth(func(w http.ResponseWriter, r *http.Request) {
		v, ok := get()[r.PathValue("id")]
		if !ok {
			writeError(w, errNotFound)
			return
		}
		writeJSON(w, 200, public(v))
	}))
	save := func(w http.ResponseWriter, r *http.Request, key string, create bool) {
		var item T
		body, err := io.ReadAll(r.Body)
		if err == nil {
			dec := json.NewDecoder(strings.NewReader(string(body)))
			dec.DisallowUnknownFields() // a misspelt setting must not be ignored
			err = dec.Decode(&item)
		}
		if err != nil {
			writeError(w, err)
			return
		}
		if key != "" {
			*id(&item) = key
		}
		key = *id(&item)
		err = s.p.Store.Update(func(d *store.Data) error {
			m := table(d)
			old, exists := m[key]
			if exists && create {
				return errExists
			}
			var prev *T
			if exists {
				prev = &old
			}
			if err := prepare(&item, prev); err != nil {
				return err
			}
			if err := checkNumbers(d, key, item); err != nil {
				return err
			}
			m[key] = item
			return nil
		})
		if err != nil {
			writeError(w, err)
			return
		}
		code := 200
		if create {
			code = 201
		}
		writeJSON(w, code, public(item))
	}
	mux.HandleFunc("POST /api/v1/"+path, s.auth(func(w http.ResponseWriter, r *http.Request) { save(w, r, "", true) }))
	mux.HandleFunc("PUT /api/v1/"+path+"/{id}", s.auth(func(w http.ResponseWriter, r *http.Request) { save(w, r, r.PathValue("id"), false) }))
	mux.HandleFunc("DELETE /api/v1/"+path+"/{id}", s.auth(func(w http.ResponseWriter, r *http.Request) {
		err := s.p.Store.Update(func(d *store.Data) error {
			m := table(d)
			if _, ok := m[r.PathValue("id")]; !ok {
				return errNotFound
			}
			delete(m, r.PathValue("id"))
			return nil
		})
		if err != nil {
			writeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}

// checkNumbers stops two objects from sharing a dialable number.
func checkNumbers(d *store.Data, key string, item any) error {
	number, own := "", ""
	switch v := item.(type) {
	case store.Extension:
		number, own = v.Number, "ext:"+key
	case store.Queue:
		number, own = v.Number, "queue:"+key
	case store.RingGroup:
		number, own = v.Number, "group:"+key
	case store.IVR:
		number, own = v.Number, "ivr:"+key
	case store.Hours:
		number, own = v.Number, "hours:"+key
	case store.Conference:
		number, own = v.Number, "conf:"+key
	}
	if dest, used := d.Numbers()[number]; used && number != "" && dest != own {
		return errors.New("number is already used by " + dest)
	}
	return nil
}

// Handler returns the HTTP handler for the API and the web phone.
func Handler(p *pbx.PBX, key string, web fs.FS, openapi []byte) http.Handler {
	s := &server{p: p, key: key}
	mux := http.NewServeMux()
	realm := p.Cfg.SIP.Realm

	resource(s, mux, "extensions",
		func(d *store.Data) map[string]store.Extension { return d.Extensions },
		func(e *store.Extension) *string { return &e.Number },
		func(e, old *store.Extension) error { return e.Prepare(realm, old) },
		func(e store.Extension) store.Extension { e.HA1, e.Password = "", ""; return e })
	resource(s, mux, "trunks",
		func(d *store.Data) map[string]store.Trunk { return d.Trunks },
		func(t *store.Trunk) *string { return &t.Name },
		func(t, old *store.Trunk) error { return t.Prepare(old) },
		func(t store.Trunk) store.Trunk { t.Password = ""; return t })
	resource(s, mux, "inbound-routes",
		func(d *store.Data) map[string]store.InboundRoute { return d.Inbound },
		func(r *store.InboundRoute) *string { return &r.Name },
		func(r, _ *store.InboundRoute) error { return r.Prepare() },
		func(r store.InboundRoute) store.InboundRoute { return r })
	resource(s, mux, "outbound-routes",
		func(d *store.Data) map[string]store.OutboundRoute { return d.Outbound },
		func(r *store.OutboundRoute) *string { return &r.Name },
		func(r, _ *store.OutboundRoute) error { return r.Prepare() },
		func(r store.OutboundRoute) store.OutboundRoute { return r })
	resource(s, mux, "queues",
		func(d *store.Data) map[string]store.Queue { return d.Queues },
		func(q *store.Queue) *string { return &q.Name },
		func(q, _ *store.Queue) error { return q.Prepare() },
		func(q store.Queue) store.Queue { return q })

	get := func(path string, h http.HandlerFunc) { mux.HandleFunc("GET "+path, s.auth(h)) }

	mux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /api/openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		_, _ = w.Write(openapi)
	})
	// What the web phone needs to reach SIP over WebSocket.
	get("/api/v1/webphone", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, map[string]string{"ws": p.Cfg.SIP.WS, "wss": p.Cfg.SIP.WSS})
	})
	get("/api/v1/registrations", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, p.Registrations()) })
	get("/api/v1/status/trunks", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, p.TrunkStatuses()) })
	get("/api/v1/status/trunks/{name}/trace", func(w http.ResponseWriter, r *http.Request) {
		msgs := p.TrunkTrace(r.PathValue("name"))
		if r.URL.Query().Get("format") == "text" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = io.WriteString(w, trace.Ladder(msgs))
			return
		}
		writeJSON(w, 200, msgs)
	})
	get("/api/v1/sip/messages", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, p.Trace.Search(r.URL.Query().Get("q"), 200))
	})

	get("/api/v1/calls", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, p.Calls()) })
	get("/api/v1/history", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, p.History()) })
	get("/api/v1/calls/{id}", func(w http.ResponseWriter, r *http.Request) {
		c, ok := p.Call(r.PathValue("id"))
		if !ok {
			writeError(w, errNotFound)
			return
		}
		writeJSON(w, 200, c)
	})
	get("/api/v1/calls/{id}/trace", func(w http.ResponseWriter, r *http.Request) {
		c, ok := p.Call(r.PathValue("id"))
		if !ok {
			writeError(w, errNotFound)
			return
		}
		writeJSON(w, 200, map[string]any{"call": c, "messages": p.Trace.Messages(c.SIPCallIDs...)})
	})
	get("/api/v1/calls/{id}/ladder", func(w http.ResponseWriter, r *http.Request) {
		c, ok := p.Call(r.PathValue("id"))
		if !ok {
			writeError(w, errNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, trace.Ladder(p.Trace.Messages(c.SIPCallIDs...)))
	})
	mux.HandleFunc("POST /api/v1/calls", s.auth(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ From, To, App string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, err)
			return
		}
		id, err := p.Originate(req.From, req.To, req.App)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, 202, map[string]string{"id": id})
	}))
	mux.HandleFunc("DELETE /api/v1/calls/{id}", s.auth(func(w http.ResponseWriter, r *http.Request) {
		if !p.Hangup(r.PathValue("id")) {
			writeError(w, errNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	get("/api/v1/voicemail/{ext}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, p.Voicemails(r.PathValue("ext")))
	})
	get("/api/v1/voicemail/{ext}/{id}/audio", func(w http.ResponseWriter, r *http.Request) {
		path, err := p.VoicemailPath(r.PathValue("ext"), r.PathValue("id"))
		if err != nil {
			writeError(w, errNotFound)
			return
		}
		w.Header().Set("Content-Type", "audio/wav")
		http.ServeFile(w, r, path)
	})
	mux.HandleFunc("DELETE /api/v1/voicemail/{ext}/{id}", s.auth(func(w http.ResponseWriter, r *http.Request) {
		if err := p.DeleteVoicemail(r.PathValue("ext"), r.PathValue("id")); err != nil {
			writeError(w, errNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	s.features(mux)
	get("/api/v1/events", s.events)
	get("/api/v1/calls/{id}/media", s.media)

	if web != nil {
		mux.Handle("GET /", http.FileServerFS(web))
	}
	return mux
}
