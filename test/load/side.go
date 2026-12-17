package main

// How one end of a call describes and starts its audio: plain RTP, SRTP, or a
// browser's WebRTC.

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net/netip"
	"time"

	"github.com/pion/srtp/v3"

	"engxip/internal/media"
)

const (
	mediaRTP  = "rtp"
	mediaSRTP = "srtp"
	mediaWeb  = "web"

	srtpProfile = srtp.ProtectionProfileAes128CmHmacSha1_80
)

// plainSDP describes a UDP end; key is its SRTP key, or nil.
func plainSDP(ip string, port int, key []byte) []byte {
	proto, crypto := "RTP/AVP", ""
	if key != nil {
		proto, crypto = "RTP/SAVP", "a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:"+base64.StdEncoding.EncodeToString(key)+"\r\n"
	}
	return []byte(fmt.Sprintf("v=0\r\no=load 1 1 IN IP4 %s\r\ns=-\r\nc=IN IP4 %s\r\nt=0 0\r\nm=audio %d %s 0 101\r\n"+
		"a=rtpmap:0 PCMU/8000\r\na=rtpmap:101 telephone-event/8000\r\n%sa=ptime:20\r\na=sendrecv\r\n", ip, ip, port, proto, crypto))
}

func newSRTPKey() []byte {
	k := make([]byte, 30)
	_, _ = rand.Read(k)
	return k
}

func (s *stream) secure(ours, theirs []byte) (err error) {
	if s.enc, err = srtp.CreateContext(ours[:16], ours[16:], srtpProfile); err != nil {
		return err
	}
	s.dec, err = srtp.CreateContext(theirs[:16], theirs[16:], srtpProfile)
	return err
}

func audioAddr(d media.Description) (netip.AddrPort, error) {
	ip, err := netip.ParseAddr(d.IP)
	if err != nil {
		return netip.AddrPort{}, err
	}
	return netip.AddrPortFrom(ip, uint16(d.Port)), nil
}

// side is one end of a call while it is being set up.
type side struct {
	s   *stream
	key []byte // our SRTP key, when we offered one
	// begin starts the audio once the call is up.
	begin func()
}

// open prepares an end of the given kind.
func (m *mediaEngine) side(kind, ip string) (*side, error) {
	var s *stream
	var err error
	if kind == mediaWeb {
		s, err = m.openWeb()
	} else {
		s, err = m.open(ip)
	}
	if err != nil {
		return nil, err
	}
	return &side{s: s, begin: func() {}}, nil
}

// offer is the SDP of a call we make.
func (d *side) offer(kind, ip string) ([]byte, error) {
	if d.s.web != nil {
		return d.s.web.offer()
	}
	if kind == mediaSRTP {
		d.key = newSRTPKey()
	}
	return plainSDP(ip, d.s.port(), d.key), nil
}

// accept applies the answer to our offer.
func (d *side) accept(body []byte) error {
	if d.s.web != nil {
		return d.s.web.accept(body) // audio starts when it connects
	}
	desc, err := media.ParseSDP(body)
	if err != nil {
		return err
	}
	peer, err := audioAddr(desc)
	if err != nil {
		return err
	}
	if d.key != nil {
		if desc.Crypto == nil {
			return fmt.Errorf("the answer has no SRTP key")
		}
		if err := d.s.secure(d.key, desc.Crypto); err != nil {
			return err
		}
	}
	d.begin = func() { d.s.start(peer) }
	return nil
}

// answer is our SDP for a call made to us, encrypted if the offer is.
func (d *side) answer(ip string, offer []byte) ([]byte, error) {
	if d.s.web != nil {
		return d.s.web.answer(offer)
	}
	desc, err := media.ParseSDP(offer)
	if err != nil {
		return nil, err
	}
	peer, err := audioAddr(desc)
	if err != nil {
		return nil, err
	}
	var key []byte
	if desc.Crypto != nil {
		key = newSRTPKey()
		if err := d.s.secure(key, desc.Crypto); err != nil {
			return nil, err
		}
	}
	d.begin = func() { d.s.start(peer) }
	return plainSDP(ip, d.s.port(), key), nil
}

// keys sends digits as RFC 4733 events, before the audio starts.
func (s *stream) keys(peer netip.AddrPort, digits string) error {
	ssrc, seq, ts := s.ssrc, uint16(1), uint32(0)
	for _, d := range digits {
		ts += 8 * frame
		for i, end := range []byte{0, 0, 0x80, 0x80, 0x80} {
			pkt := make([]byte, rtpHeader+4)
			pkt[0], pkt[1] = 0x80, 101
			if i == 0 {
				pkt[1] |= 0x80 // marker
			}
			binary.BigEndian.PutUint16(pkt[2:], seq)
			binary.BigEndian.PutUint32(pkt[4:], ts)
			binary.BigEndian.PutUint32(pkt[8:], ssrc)
			pkt[12], pkt[13] = byte(d-'0'), end|10
			binary.BigEndian.PutUint16(pkt[14:], uint16(frame*min(i+1, 3)))
			seq++
			if _, err := s.conn.WriteToUDPAddrPort(pkt, peer); err != nil {
				return err
			}
			time.Sleep(interval)
		}
		time.Sleep(3 * interval)
	}
	return nil
}
