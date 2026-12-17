package main

// A browser's side of a call: WebRTC with ICE, DTLS and SRTP, as the web phone
// does it. It carries the same stamped packets as plain RTP.

import (
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

type webPeer struct {
	pc    *webrtc.PeerConnection
	track *webrtc.TrackLocalStaticRTP
}

// A browser accepts audio whose SSRC differs from the one announced, as
// Asterisk's does; pion does only when none is announced.
var announcedSSRC = regexp.MustCompile(`(?m)^a=ssrc(-group)?:.*\r?\n`)

func remoteSDP(t webrtc.SDPType, body []byte) webrtc.SessionDescription {
	return webrtc.SessionDescription{Type: t, SDP: announcedSSRC.ReplaceAllString(string(body), "")}
}

// openWeb makes a peer connection; its audio flows once ICE and DTLS are done.
func (m *mediaEngine) openWeb() (*stream, error) {
	me := &webrtc.MediaEngine{}
	for _, c := range []struct {
		mime string
		pt   webrtc.PayloadType
	}{{webrtc.MimeTypePCMU, 0}, {"audio/telephone-event", 101}} {
		err := me.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: c.mime, ClockRate: 8000}, PayloadType: c.pt,
		}, webrtc.RTPCodecTypeAudio)
		if err != nil {
			return nil, err
		}
	}
	se := webrtc.SettingEngine{}
	se.SetIncludeLoopbackCandidate(true)
	// Asterisk can send audio before its answer has been read here.
	se.SetHandleUndeclaredSSRCWithoutAnswer(true)
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(me), webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, err
	}
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypePCMU, ClockRate: 8000}, "audio", "load")
	if err != nil {
		_ = pc.Close()
		return nil, err
	}
	sender, err := pc.AddTrack(track)
	if err != nil {
		_ = pc.Close()
		return nil, err
	}
	s := &stream{m: m, web: &webPeer{pc, track}, weight: 1}
	go func() { // RTCP must be read for the sender to work
		buf := make([]byte, 1500)
		for {
			if _, _, err := sender.Read(buf); err != nil {
				return
			}
		}
	}()
	pc.OnTrack(func(t *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			p, _, err := t.ReadRTP()
			if err != nil {
				return
			}
			s.heard(p.Payload)
		}
	})
	m.webOpened.Add(1)
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateConnected {
			m.webConnected.Add(1)
			s.pace()
		}
	})
	return s, nil
}

func (w *webPeer) local(desc webrtc.SessionDescription) ([]byte, error) {
	gathered := webrtc.GatheringCompletePromise(w.pc)
	if err := w.pc.SetLocalDescription(desc); err != nil {
		return nil, err
	}
	select {
	case <-gathered:
	case <-time.After(5 * time.Second):
		return nil, errors.New("gathering ICE candidates took too long")
	}
	// A browser writes the address of a candidate here. Pion leaves 0.0.0.0,
	// which Asterisk takes for a call on hold.
	return []byte(strings.ReplaceAll(w.pc.LocalDescription().SDP, "c=IN IP4 0.0.0.0", "c=IN IP4 127.0.0.1")), nil
}

func (w *webPeer) offer() ([]byte, error) {
	o, err := w.pc.CreateOffer(nil)
	if err != nil {
		return nil, err
	}
	return w.local(o)
}

func (w *webPeer) answer(offer []byte) ([]byte, error) {
	if err := w.pc.SetRemoteDescription(remoteSDP(webrtc.SDPTypeOffer, offer)); err != nil {
		return nil, err
	}
	a, err := w.pc.CreateAnswer(nil)
	if err != nil {
		return nil, err
	}
	return w.local(a)
}

func (w *webPeer) accept(answer []byte) error {
	return w.pc.SetRemoteDescription(remoteSDP(webrtc.SDPTypeAnswer, answer))
}

func (w *webPeer) write(h rtp.Header, payload []byte) error {
	// Pion may keep the packet, so it gets its own copy.
	return w.track.WriteRTP(&rtp.Packet{Header: h, Payload: append([]byte(nil), payload...)})
}
