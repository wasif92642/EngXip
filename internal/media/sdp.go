package media

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/pion/sdp/v3"
)

func randUint32() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:]) // crypto/rand does not fail on supported systems
	return binary.BigEndian.Uint32(b[:])
}

// Description is what the PBX needs from a peer's SDP.
type Description struct {
	IP        string
	Port      int
	Codecs    []Codec // audio codecs we support, in the peer's order
	DTMFPT    uint8   // telephone-event payload type, 0 if not offered
	Crypto    []byte  // SDES master key and salt, nil without SRTP
	CryptoTag string
	Direction string // sendrecv, sendonly, recvonly, inactive
	WebRTC    bool
}

type Codec struct {
	Name string
	PT   uint8
}

const cryptoSuite = "AES_CM_128_HMAC_SHA1_80"

// ParseSDP reads the first audio stream.
func ParseSDP(body []byte) (Description, error) {
	d := Description{Direction: "sendrecv"}
	var s sdp.SessionDescription
	if err := s.Unmarshal(body); err != nil {
		return d, fmt.Errorf("invalid SDP: %w", err)
	}
	for _, m := range s.MediaDescriptions {
		if m.MediaName.Media != "audio" {
			continue
		}
		d.Port = m.MediaName.Port.Value
		conn := m.ConnectionInformation
		if conn == nil {
			conn = s.ConnectionInformation
		}
		if conn != nil && conn.Address != nil {
			d.IP = conn.Address.Address
		}
		d.WebRTC = slices.Contains(m.MediaName.Protos, "TLS")

		names := map[string]string{"0": "PCMU", "8": "PCMA"}
		attrs := append(slices.Clone(s.Attributes), m.Attributes...)
		for _, a := range attrs {
			switch a.Key {
			case "rtpmap":
				pt, enc, _ := strings.Cut(a.Value, " ")
				names[pt] = strings.ToUpper(enc)
			case "sendrecv", "sendonly", "recvonly", "inactive":
				d.Direction = a.Key
			case "crypto":
				f := strings.Fields(a.Value)
				if d.Crypto != nil || len(f) < 3 || f[1] != cryptoSuite {
					continue
				}
				key, _, _ := strings.Cut(strings.TrimPrefix(f[2], "inline:"), "|")
				raw, err := base64.StdEncoding.DecodeString(key)
				if err == nil && len(raw) == 30 {
					d.Crypto, d.CryptoTag = raw, f[0]
				}
			}
		}
		for _, f := range m.MediaName.Formats {
			pt, err := strconv.ParseUint(f, 10, 7)
			if err != nil {
				continue
			}
			switch names[f] {
			case "PCMU", "PCMU/8000", "PCMU/8000/1":
				d.Codecs = append(d.Codecs, Codec{"PCMU", uint8(pt)})
			case "PCMA", "PCMA/8000", "PCMA/8000/1":
				d.Codecs = append(d.Codecs, Codec{"PCMA", uint8(pt)})
			case "TELEPHONE-EVENT/8000":
				d.DTMFPT = uint8(pt)
			}
		}
		return d, nil
	}
	return d, errors.New("SDP has no audio stream")
}

// Pick returns the first codec of the peer that is also allowed.
func (d Description) Pick(allowed []string) (Codec, bool) {
	for _, c := range d.Codecs {
		if len(allowed) == 0 || slices.Contains(allowed, c.Name) {
			return c, true
		}
	}
	return Codec{}, false
}

func buildSDP(ip string, port int, codecs []Codec, dtmfPT uint8, crypto []byte, tag, direction string, id uint32) []byte {
	proto := "RTP/AVP"
	if crypto != nil {
		proto = "RTP/SAVP"
	}
	fam := "IP4"
	if strings.Contains(ip, ":") {
		fam = "IP6"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "v=0\r\no=engxip %d 1 IN %s %s\r\ns=Engxip\r\nc=IN %s %s\r\nt=0 0\r\n", id, fam, ip, fam, ip)
	fmt.Fprintf(&b, "m=audio %d %s", port, proto)
	for _, c := range codecs {
		fmt.Fprintf(&b, " %d", c.PT)
	}
	if dtmfPT != 0 {
		fmt.Fprintf(&b, " %d", dtmfPT)
	}
	b.WriteString("\r\n")
	for _, c := range codecs {
		fmt.Fprintf(&b, "a=rtpmap:%d %s/8000\r\n", c.PT, c.Name)
	}
	if dtmfPT != 0 {
		fmt.Fprintf(&b, "a=rtpmap:%d telephone-event/8000\r\na=fmtp:%d 0-16\r\n", dtmfPT, dtmfPT)
	}
	if crypto != nil {
		fmt.Fprintf(&b, "a=crypto:%s %s inline:%s\r\n", tag, cryptoSuite, base64.StdEncoding.EncodeToString(crypto))
	}
	fmt.Fprintf(&b, "a=ptime:20\r\na=%s\r\n", direction)
	return []byte(b.String())
}
