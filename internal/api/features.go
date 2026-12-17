package api

// Routes for call handling features, recordings and uploaded audio.

import (
	"io"
	"net/http"

	"engxip/internal/store"
)

// maxAudio is the largest upload: about eleven minutes of 8 kHz audio.
const maxAudio = 10 << 20

func (s *server) features(mux *http.ServeMux) {
	p := s.p
	resource(s, mux, "ring-groups",
		func(d *store.Data) map[string]store.RingGroup { return d.RingGroups },
		func(g *store.RingGroup) *string { return &g.Name },
		func(g, _ *store.RingGroup) error { return g.Prepare() },
		func(g store.RingGroup) store.RingGroup { return g })
	resource(s, mux, "ivrs",
		func(d *store.Data) map[string]store.IVR { return d.IVRs },
		func(v *store.IVR) *string { return &v.Name },
		func(v, _ *store.IVR) error { return v.Prepare() },
		func(v store.IVR) store.IVR { return v })
	resource(s, mux, "hours",
		func(d *store.Data) map[string]store.Hours { return d.Hours },
		func(h *store.Hours) *string { return &h.Name },
		func(h, _ *store.Hours) error { return h.Prepare() },
		func(h store.Hours) store.Hours { return h })
	resource(s, mux, "conferences",
		func(d *store.Data) map[string]store.Conference { return d.Conferences },
		func(c *store.Conference) *string { return &c.Name },
		func(c, _ *store.Conference) error { return c.Prepare() },
		func(c store.Conference) store.Conference { return c })
	resource(s, mux, "blocked",
		func(d *store.Data) map[string]store.Blocked { return d.Blocked },
		func(b *store.Blocked) *string { return &b.Name },
		func(b, _ *store.Blocked) error { return b.Prepare() },
		func(b store.Blocked) store.Blocked { return b })

	noContent := func(w http.ResponseWriter, err error) {
		if err != nil {
			writeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}

	mux.HandleFunc("GET /api/v1/parking", s.auth(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, p.Parked())
	}))

	mux.HandleFunc("POST /api/v1/calls/{id}/recording", s.auth(func(w http.ResponseWriter, r *http.Request) {
		noContent(w, p.Record(r.PathValue("id"), true))
	}))
	mux.HandleFunc("DELETE /api/v1/calls/{id}/recording", s.auth(func(w http.ResponseWriter, r *http.Request) {
		noContent(w, p.Record(r.PathValue("id"), false))
	}))
	mux.HandleFunc("GET /api/v1/recordings", s.auth(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, p.Recordings())
	}))
	mux.HandleFunc("GET /api/v1/recordings/{id}/audio", s.auth(func(w http.ResponseWriter, r *http.Request) {
		path, err := p.RecordingPath(r.PathValue("id"))
		if err != nil {
			writeError(w, errNotFound)
			return
		}
		w.Header().Set("Content-Type", "audio/wav")
		http.ServeFile(w, r, path)
	}))
	mux.HandleFunc("DELETE /api/v1/recordings/{id}", s.auth(func(w http.ResponseWriter, r *http.Request) {
		if err := p.DeleteRecording(r.PathValue("id")); err != nil {
			writeError(w, errNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	upload := func(dir, param string) http.HandlerFunc {
		return s.authLimit(maxAudio, func(w http.ResponseWriter, r *http.Request) {
			wav, err := io.ReadAll(r.Body)
			if err == nil {
				err = p.SaveAudio(dir, r.PathValue(param), wav)
			}
			noContent(w, err)
		})
	}
	remove := func(dir, param string) http.HandlerFunc {
		return s.auth(func(w http.ResponseWriter, r *http.Request) {
			if err := p.DeleteAudio(dir, r.PathValue(param)); err != nil {
				writeError(w, errNotFound)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}
	mux.HandleFunc("GET /api/v1/prompts", s.auth(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, p.Prompts())
	}))
	mux.HandleFunc("PUT /api/v1/prompts/{name}", upload("prompts", "name"))
	mux.HandleFunc("DELETE /api/v1/prompts/{name}", remove("prompts", "name"))
	mux.HandleFunc("PUT /api/v1/extensions/{id}/greeting", upload("greetings", "id"))
	mux.HandleFunc("DELETE /api/v1/extensions/{id}/greeting", remove("greetings", "id"))
}
