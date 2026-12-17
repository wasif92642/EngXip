package media

import (
	"crypto/rand"
	"errors"
	"net"
	"net/netip"
	"sync"

	"github.com/pion/rtp"
	"github.com/pion/srtp/v3"
)

// RTPLeg is plain RTP or SDES-SRTP over UDP, as used by trunks and SIP phones.
type RTPLeg struct {
	*rxtx
	conn *net.UDPConn
	ip   string // advertised address

	cmu       sync.Mutex
	remote    netip.AddrPort
	signalled netip.AddrPort
	latched   bool
	enc, dec  *srtp.Context
	localKey  []byte
	tag       string
	offered   []Codec
	sdpID     uint32

	// Send buffers, reused for every packet and guarded by txMu.
	txPacket  rtp.Packet
	txPayload []byte
	txWire    []byte
	txSealed  []byte
}

var ports struct {
	sync.Mutex
	next int
}

// NewRTP opens a UDP socket on an even port in [lo,hi] and advertises ip.
func NewRTP(ip string, lo, hi int) (*RTPLeg, error) {
	ports.Lock()
	defer ports.Unlock()
	lo += lo % 2
	for range (hi - lo) / 2 {
		if ports.next < lo || ports.next >= hi {
			ports.next = lo
		}
		port := ports.next
		ports.next += 2
		conn, err := net.ListenUDP("udp", &net.UDPAddr{Port: port})
		if err != nil {
			continue
		}
		l := &RTPLeg{rxtx: newRxTx("rtp"), conn: conn, ip: ip, sdpID: randUint32()}
		go l.read()
		return l, nil
	}
	return nil, errors.New("no free media port: widen media.port_min/port_max")
}

func (l *RTPLeg) port() int { return l.conn.LocalAddr().(*net.UDPAddr).Port }

func newKey() []byte {
	k := make([]byte, 30)
	_, _ = rand.Read(k)
	return k
}

// Offer creates the SDP for an outbound call.
func (l *RTPLeg) Offer(codecs []string, secure bool) []byte {
	l.cmu.Lock()
	defer l.cmu.Unlock()
	if len(codecs) == 0 {
		codecs = []string{"PCMU", "PCMA"}
	}
	l.offered = nil
	for _, c := range codecs {
		pt := uint8(0)
		if c == "PCMA" {
			pt = 8
		}
		l.offered = append(l.offered, Codec{c, pt})
	}
	if secure {
		l.localKey, l.tag = newKey(), "1"
		l.kind("srtp")
	}
	l.setFormat(l.offered[0], 101)
	return buildSDP(l.ip, l.port(), l.offered, 101, l.localKey, l.tag, "sendrecv", l.sdpID)
}

// SetAnswer applies the peer's answer to our offer. It may be called again
// (early media, then the final answer).
func (l *RTPLeg) SetAnswer(d Description) error {
	l.cmu.Lock()
	defer l.cmu.Unlock()
	allowed := []string{}
	for _, c := range l.offered {
		allowed = append(allowed, c.Name)
	}
	c, ok := d.Pick(allowed)
	if !ok {
		return errors.New("no common codec")
	}
	if l.localKey != nil && d.Crypto == nil {
		return errors.New("peer answered without SRTP")
	}
	l.setFormat(c, d.DTMFPT)
	return l.connect(d)
}

// Answer negotiates against the peer's offer and returns our SDP.
func (l *RTPLeg) Answer(d Description, allowed []string, requireSRTP bool) ([]byte, error) {
	l.cmu.Lock()
	defer l.cmu.Unlock()
	c, ok := d.Pick(allowed)
	if !ok {
		return nil, errors.New("no common codec (PCMU or PCMA required)")
	}
	if requireSRTP && d.Crypto == nil {
		return nil, errors.New("SRTP required but not offered")
	}
	if d.Crypto != nil && l.localKey == nil {
		l.localKey, l.tag = newKey(), d.CryptoTag
		l.kind("srtp")
	}
	l.setFormat(c, d.DTMFPT)
	if err := l.connect(d); err != nil {
		return nil, err
	}
	dir := map[string]string{"sendonly": "recvonly", "recvonly": "sendonly", "inactive": "inactive"}[d.Direction]
	if dir == "" {
		dir = "sendrecv"
	}
	return buildSDP(l.ip, l.port(), []Codec{c}, d.DTMFPT, l.localKey, l.tag, dir, l.sdpID), nil
}

func (l *RTPLeg) kind(k string) {
	l.mu.Lock()
	l.stats.Kind = k
	l.mu.Unlock()
}

func (l *RTPLeg) setFormat(c Codec, dtmfPT uint8) {
	l.mu.Lock()
	l.codec, l.audioPT, l.dtmfPT = c.Name, c.PT, dtmfPT
	l.mu.Unlock()
}

func (l *RTPLeg) connect(d Description) error {
	if d.Crypto != nil && l.localKey != nil {
		var err error
		const profile = srtp.ProtectionProfileAes128CmHmacSha1_80
		if l.enc, err = srtp.CreateContext(l.localKey[:16], l.localKey[16:], profile); err != nil {
			return err
		}
		if l.dec, err = srtp.CreateContext(d.Crypto[:16], d.Crypto[16:], profile); err != nil {
			return err
		}
	}
	addr, err := netip.ParseAddr(d.IP)
	if err != nil {
		a, err := net.ResolveIPAddr("ip", d.IP)
		if err != nil {
			return err
		}
		addr, _ = netip.AddrFromSlice(a.IP)
	}
	ap := netip.AddrPortFrom(addr.Unmap(), uint16(d.Port))
	if ap != l.signalled {
		l.signalled, l.remote, l.latched = ap, ap, false
		l.mu.Lock()
		l.stats.Remote = ap.String()
		l.mu.Unlock()
	}
	return nil
}

func (l *RTPLeg) read() {
	// Reused for every packet: receive keeps nothing that points into them.
	buf := make([]byte, 2000)
	var plain []byte
	var p rtp.Packet
	for {
		n, from, err := l.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
		data := buf[:n]
		// Drop RTCP (RFC 5761 range) and anything that is not RTP version 2.
		if n < 12 || data[0]>>6 != 2 || (data[1] >= 192 && data[1] <= 223) {
			continue
		}
		l.cmu.Lock()
		if l.dec != nil {
			opened, err := l.dec.DecryptRTP(plain, data, nil)
			if err != nil {
				l.cmu.Unlock()
				continue
			}
			plain, data = opened, opened
		}
		// Symmetric RTP: behind NAT the real source differs from the SDP.
		// Latch once, on the first valid packet, to limit stream hijacking.
		if !l.latched && l.signalled.IsValid() {
			l.latched = true
			if from != l.remote {
				l.remote = from
				l.mu.Lock()
				l.stats.Remote = from.String()
				l.mu.Unlock()
			}
		}
		ok := !l.latched || from == l.remote
		l.cmu.Unlock()
		if !ok {
			continue
		}
		if p.Unmarshal(data) == nil {
			l.receive(&p)
		}
	}
}

// write sends one packet. The caller holds txMu.
func (l *RTPLeg) write(p *rtp.Packet) error {
	if size := p.MarshalSize(); cap(l.txWire) < size {
		l.txWire = make([]byte, size)
	}
	n, err := p.MarshalTo(l.txWire[:cap(l.txWire)])
	if err != nil {
		return err
	}
	b := l.txWire[:n]
	// cmu is also taken for every packet received, so it is not held while
	// sending.
	l.cmu.Lock()
	remote := l.remote
	if !remote.IsValid() || remote.Port() == 0 || remote.Addr().IsUnspecified() {
		l.cmu.Unlock()
		return nil
	}
	if l.enc != nil {
		if l.txSealed, err = l.enc.EncryptRTP(l.txSealed, b, nil); err != nil {
			l.cmu.Unlock()
			return err
		}
		b = l.txSealed
	}
	l.cmu.Unlock()
	// A send error (e.g. ICMP unreachable) must not end the call.
	if _, err := l.conn.WriteToUDPAddrPort(b, remote); err == nil {
		l.mu.Lock()
		l.stats.TxPackets++
		l.mu.Unlock()
	}
	return nil
}

func (l *RTPLeg) Send(pcm []int16) error {
	if l.ctx.Err() != nil {
		return l.ctx.Err()
	}
	l.txMu.Lock()
	defer l.txMu.Unlock()
	l.audioPacket(&l.txPacket, l.txPayload, pcm)
	l.txPayload = l.txPacket.Payload
	return l.write(&l.txPacket)
}

func (l *RTPLeg) SendDTMF(d rune) error { return l.sendDTMF(d, l.write) }

func (l *RTPLeg) Close() error {
	l.stop()
	return l.conn.Close()
}
