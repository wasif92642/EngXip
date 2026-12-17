package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"engxip/internal/media"
	"engxip/internal/pbx"
)

func (s *server) events(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ch, cancel := s.p.Bus.Subscribe()
	defer cancel()
	ctx := ws.CloseRead(r.Context())
	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()
	for {
		var err error
		select {
		case <-ctx.Done():
			return
		case e := <-ch:
			err = wsjson.Write(ctx, ws, e)
		case <-ping.C:
			err = ws.Ping(ctx)
		}
		if err != nil {
			return
		}
	}
}

func rate(r *http.Request, name string) (int, bool) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return media.SampleRate, true
	}
	n, err := strconv.Atoi(v)
	return n, err == nil && slices.Contains([]int{8000, 16000, 24000, 48000}, n)
}

// media bridges one call to a WebSocket: binary frames are 16-bit
// little-endian mono PCM, text frames are JSON control messages and events.
func (s *server) media(w http.ResponseWriter, r *http.Request) {
	sendRate, ok1 := rate(r, "send_rate") // PBX to application
	recvRate, ok2 := rate(r, "recv_rate") // application to PBX
	if !ok1 || !ok2 {
		writeJSON(w, 400, map[string]string{"error": "rates must be 8000, 16000, 24000 or 48000"})
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(2 << 20)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	st := pbx.NewStream()
	if err := s.p.Attach(ctx, r.PathValue("id"), st); err != nil {
		_ = ws.Close(websocket.StatusPolicyViolation, err.Error())
		return
	}
	defer st.Close()

	go func() { // application to PBX; unbuffered sends keep audio and commands in order
		defer st.Close()
		for {
			typ, data, err := ws.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				pcm := media.Resample(media.Samples(data), recvRate, media.SampleRate)
				select {
				case st.FromApp <- pcm:
				case <-st.Done:
					return
				}
				continue
			}
			var c pbx.Control
			if json.Unmarshal(data, &c) != nil {
				continue
			}
			select {
			case st.Controls <- c:
			case <-st.Done:
				return
			}
		}
	}()

	writeAudio := func(f []int16) error {
		return ws.Write(ctx, websocket.MessageBinary, media.Bytes(media.Resample(f, media.SampleRate, sendRate)))
	}
	for {
		select {
		case f := <-st.Audio:
			if writeAudio(f) != nil {
				return
			}
		case e := <-st.Events:
			if wsjson.Write(ctx, ws, e) != nil {
				return
			}
		case <-st.Done:
			for { // deliver the last events, such as "stop"
				select {
				case e := <-st.Events:
					_ = wsjson.Write(ctx, ws, e)
				default:
					_ = ws.Close(websocket.StatusNormalClosure, "call ended")
					return
				}
			}
		}
	}
}
