package pbx

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"engxip/internal/media"
)

// Recording describes a stored call recording.
type Recording struct {
	ID      string    `json:"id"`
	CallID  string    `json:"call_id"`
	From    string    `json:"from"`
	To      string    `json:"to"`
	Time    time.Time `json:"time"`
	Seconds int       `json:"seconds"`
}

type recording struct {
	rec  *media.Recorder
	info Recording
}

func (p *PBX) startRecording(call *Call) error {
	call.mu.Lock()
	defer call.mu.Unlock()
	if call.ctx.Err() != nil {
		return errors.New("call ended")
	}
	if call.rec.Load() != nil {
		return nil
	}
	dir := p.dataPath("recordings")
	if err := mkdir(dir); err != nil {
		return err
	}
	r := &recording{info: Recording{ID: newID(), CallID: call.info.ID, From: call.info.From, To: call.info.To, Time: time.Now().UTC()}}
	var err error
	if r.rec, err = media.NewRecorder(filepath.Join(dir, r.info.ID+".wav")); err != nil {
		return err
	}
	call.rec.Store(r)
	call.info.Events = append(call.info.Events, CallEvent{time.Now().UTC(), "recording started"})
	return nil
}

func (p *PBX) stopRecording(call *Call) {
	call.mu.Lock()
	r := call.rec.Swap(nil)
	call.mu.Unlock()
	if r == nil {
		return
	}
	seconds, err := r.rec.Close()
	r.info.Seconds = seconds
	if err == nil {
		var b []byte
		if b, err = json.Marshal(r.info); err == nil {
			err = os.WriteFile(p.dataPath("recordings", r.info.ID+".json"), b, 0o600)
		}
	}
	if err != nil {
		call.logf("recording not saved: %v", err)
		return
	}
	call.logf("recording saved (%ds)", seconds)
	p.Bus.Publish("recording.ready", r.info)
}

// Record starts or stops recording a live call.
func (p *PBX) Record(callID string, on bool) error {
	c := p.liveCall(callID)
	if c == nil {
		return errors.New("no such call")
	}
	if on {
		return p.startRecording(c)
	}
	p.stopRecording(c)
	return nil
}

// autoRecord reports whether a party's settings ask for recording.
func (p *PBX) autoRecord(parties ...*party) bool {
	d := p.Store.Snapshot()
	for _, pt := range parties {
		if d.Extensions[pt.ext].Record || (pt.trunk != "" && d.Trunks[pt.trunk].Record) {
			return true
		}
	}
	return false
}

// Recordings lists finished recordings, newest first.
func (p *PBX) Recordings() []Recording {
	out := []Recording{}
	files, _ := filepath.Glob(p.dataPath("recordings", "*.json"))
	for _, f := range files {
		var r Recording
		if b, err := os.ReadFile(f); err == nil && json.Unmarshal(b, &r) == nil {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b Recording) int { return b.Time.Compare(a.Time) })
	return out
}

// RecordingPath returns the audio file of a finished recording.
func (p *PBX) RecordingPath(id string) (string, error) {
	if !idRe.MatchString(id) {
		return "", errors.New("no such recording")
	}
	path := p.dataPath("recordings", id+".wav")
	_, err := os.Stat(path)
	return path, err
}

func (p *PBX) DeleteRecording(id string) error {
	path, err := p.RecordingPath(id)
	if err != nil {
		return err
	}
	return errors.Join(os.Remove(path), os.Remove(p.dataPath("recordings", id+".json")))
}
