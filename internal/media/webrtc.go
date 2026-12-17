package media

import (
	"errors"
	"regexp"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// WebRTCLeg connects a browser softphone: ICE + DTLS-SRTP, G.711 audio.
type WebRTCLeg struct {
	*rxtx
	pc    *webrtc.PeerConnection
	track *webrtc.TrackLocalStaticRTP
}

type WebRTCConfig struct {
	PortMin, PortMax int
	ExternalIP       string
}

func NewWebRTC(cfg WebRTCConfig) (*WebRTCLeg, error) {
	me := &webrtc.MediaEngine{}
	for _, c := range []struct {
		mime string
		pt   webrtc.PayloadType
	}{{webrtc.MimeTypePCMU, 0}, {webrtc.MimeTypePCMA, 8}, {"audio/telephone-event", 101}} {
		err := me.RegisterCodec(webrtc.RTPCodecParameters{
			RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: c.mime, ClockRate: SampleRate},
			PayloadType:        c.pt,
		}, webrtc.RTPCodecTypeAudio)
		if err != nil {
			return nil, err
		}
	}
	se := webrtc.SettingEngine{}
	if err := se.SetEphemeralUDPPortRange(uint16(cfg.PortMin), uint16(cfg.PortMax)); err != nil {
		return nil, err
	}
	se.SetIncludeLoopbackCandidate(true)
	if cfg.ExternalIP != "" {
		se.SetNAT1To1IPs([]string{cfg.ExternalIP}, webrtc.ICECandidateTypeSrflx)
	}
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(me), webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, err
	}
	l := &WebRTCLeg{rxtx: newRxTx("webrtc"), pc: pc}
	l.track, err = webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypePCMU, ClockRate: SampleRate}, "audio", "engxip")
	if err != nil {
		pc.Close()
		return nil, err
	}
	sender, err := pc.AddTrack(l.track)
	if err != nil {
		pc.Close()
		return nil, err
	}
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
			l.receive(p)
		}
	})
	return l, nil
}

func (l *WebRTCLeg) local(desc webrtc.SessionDescription) ([]byte, error) {
	gathered := webrtc.GatheringCompletePromise(l.pc)
	if err := l.pc.SetLocalDescription(desc); err != nil {
		return nil, err
	}
	select {
	case <-gathered:
	case <-time.After(3 * time.Second):
	}
	return []byte(l.pc.LocalDescription().SDP), nil
}

func (l *WebRTCLeg) apply(sdp []byte) error {
	d, err := ParseSDP(sdp)
	if err != nil {
		return err
	}
	c, ok := d.Pick([]string{"PCMU"})
	if !ok {
		return errors.New("browser did not offer PCMU")
	}
	l.mu.Lock()
	l.codec, l.audioPT, l.dtmfPT = c.Name, c.PT, d.DTMFPT
	l.stats.Remote = "browser"
	l.mu.Unlock()
	return nil
}

// Answer accepts the browser's offer.
func (l *WebRTCLeg) Answer(offer []byte) ([]byte, error) {
	if err := l.apply(offer); err != nil {
		return nil, err
	}
	if err := l.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: string(offer)}); err != nil {
		return nil, err
	}
	a, err := l.pc.CreateAnswer(nil)
	if err != nil {
		return nil, err
	}
	answer, err := l.local(a)
	if err != nil {
		return nil, err
	}
	return mirrorDirection(offer, answer), nil
}

var directionLine = regexp.MustCompile(`(?m)^a=(sendrecv|sendonly|recvonly|inactive)\r?$`)

// mirrorDirection makes the answer match the offered direction (RFC 3264).
// Pion keeps answering sendrecv to a hold offer, which browsers reject.
func mirrorDirection(offer, answer []byte) []byte {
	d, err := ParseSDP(offer)
	if err != nil {
		return answer
	}
	want := map[string]string{"sendonly": "recvonly", "recvonly": "sendonly", "inactive": "inactive"}[d.Direction]
	if want == "" {
		want = "sendrecv"
	}
	return directionLine.ReplaceAll(answer, []byte("a="+want+"\r"))
}

// Offer creates our offer for a call to a browser.
func (l *WebRTCLeg) Offer() ([]byte, error) {
	o, err := l.pc.CreateOffer(nil)
	if err != nil {
		return nil, err
	}
	return l.local(o)
}

// SetAnswer applies the browser's answer to our offer.
func (l *WebRTCLeg) SetAnswer(answer []byte) error {
	if l.pc.SignalingState() == webrtc.SignalingStateStable {
		return nil // already applied from early media
	}
	if err := l.apply(answer); err != nil {
		return err
	}
	return l.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: string(answer)})
}

func (l *WebRTCLeg) write(p *rtp.Packet) error {
	if err := l.track.WriteRTP(p); err == nil {
		l.mu.Lock()
		l.stats.TxPackets++
		l.mu.Unlock()
	}
	return nil
}

func (l *WebRTCLeg) Send(pcm []int16) error {
	if l.ctx.Err() != nil {
		return l.ctx.Err()
	}
	l.txMu.Lock()
	defer l.txMu.Unlock()
	p := new(rtp.Packet) // Pion may keep the packet, so it is not reused
	l.audioPacket(p, nil, pcm)
	return l.write(p)
}

// SendDTMF is not needed toward a browser: digits there are only for the user.
func (l *WebRTCLeg) SendDTMF(rune) error { return nil }

func (l *WebRTCLeg) Close() error {
	l.stop()
	return l.pc.Close()
}
