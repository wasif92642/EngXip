package main

// Lightweight RTP. media.RTPLeg is not used here: the generator must cost as
// little CPU as possible, and it needs to stamp every packet so that loss and
// delay can be measured from one end of a call to the other.

import (
	"encoding/binary"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/srtp/v3"
)

const (
	frame     = 160 // bytes of G.711 in 20 ms
	rtpHeader = 12
	interval  = 20 * time.Millisecond
	slots     = 10 // the streams of a pacer are spread over the interval

	// A stamp is written as one G.711 byte per nibble, using codes 0x80-0x8F.
	// They survive the PBX decoding to PCM and encoding again unchanged.
	stampMagic = 0x9A
	stampLen   = 1 + 16
)

var epoch = time.Now()

func clock() int64 { return int64(time.Since(epoch)) }

// histogram counts durations in 100 µs buckets up to 2 s.
type histogram struct {
	b   [20001]atomic.Uint64
	max atomic.Int64
}

func (h *histogram) add(d int64) {
	i := int(d / int64(100*time.Microsecond))
	h.b[max(0, min(i, len(h.b)-1))].Add(1)
	for {
		m := h.max.Load()
		if d <= m || h.max.CompareAndSwap(m, d) {
			return
		}
	}
}

// quantile is in milliseconds.
func (h *histogram) quantile(q float64) float64 {
	var total, seen uint64
	for i := range h.b {
		total += h.b[i].Load()
	}
	if total == 0 {
		return 0
	}
	for i := range h.b {
		seen += h.b[i].Load()
		if float64(seen) >= q*float64(total) {
			return float64(i+1) / 10
		}
	}
	return float64(len(h.b)) / 10
}

// window collects what happens to packets stamped between from and to.
type window struct {
	from, to       int64
	sent, received atomic.Uint64
	delay          histogram
	late           histogram     // how late the generator sent its own packets
	queueRx        atomic.Uint64 // packets received by callers waiting in a queue
}

type mediaEngine struct {
	win    atomic.Pointer[window]
	pacers []*pacer
	next   atomic.Uint64
	stop   chan struct{}

	webOpened, webConnected atomic.Int64 // browser legs
}

type pacer struct {
	mu    sync.Mutex
	slots [slots]map[*stream]struct{}
}

// newMediaEngine sends with n threads; see -pacers.
func newMediaEngine(n int) *mediaEngine {
	if n < 1 {
		n = 4
	}
	m := &mediaEngine{stop: make(chan struct{}), pacers: make([]*pacer, n)}
	for i := range m.pacers {
		p := &pacer{}
		for s := range p.slots {
			p.slots[s] = map[*stream]struct{}{}
		}
		m.pacers[i] = p
		go m.pace(p)
	}
	return m
}

func (m *mediaEngine) pace(p *pacer) {
	buf := make([]byte, rtpHeader+frame)
	const step = interval / slots
	next := clock()
	for i := 0; ; i = (i + 1) % slots {
		next += int64(step)
		if wait := next - clock(); wait > 0 {
			time.Sleep(time.Duration(wait))
		}
		select {
		case <-m.stop:
			return
		default:
		}
		w := m.win.Load()
		if w != nil {
			if now := clock(); now >= w.from && now < w.to {
				w.late.add(now - next)
			}
		}
		p.mu.Lock()
		for s := range p.slots[i] {
			s.send(buf, w)
		}
		p.mu.Unlock()
	}
}

// stream is one end of one call's audio.
type stream struct {
	m    *mediaEngine
	conn *net.UDPConn
	// queue marks a caller in a queue: it hears music, nobody hears it. It is
	// atomic because it is set after the goroutine that reads it has started.
	queue atomic.Bool
	// silent sends silence: the listeners of a conference. Otherwise weight is
	// how many ends should hear each packet.
	silent bool
	weight uint64

	enc, dec *srtp.Context // SRTP, nil for plain RTP
	web      *webPeer      // a browser leg instead of a UDP socket

	peer   netip.AddrPort
	seq    uint16
	ts     uint32
	ssrc   uint32
	pacer  *pacer
	slot   int
	mu     sync.Mutex // guards pacer, slot and closed
	closed bool
	once   sync.Once
}

// open reserves a socket on ip; its port goes into the SDP.
func (m *mediaEngine) open(ip string) (*stream, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(ip)})
	if err != nil {
		return nil, err
	}
	s := &stream{m: m, conn: conn, ssrc: rand.Uint32(), seq: uint16(rand.Uint32()), weight: 1}
	go s.read()
	return s, nil
}

func (s *stream) port() int { return s.conn.LocalAddr().(*net.UDPAddr).Port }

// start sends audio to peer until close.
func (s *stream) start(peer netip.AddrPort) {
	s.peer = peer
	s.pace()
}

// pace puts the stream on a sender thread. A browser leg does this itself once
// it has connected.
func (s *stream) pace() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pacer != nil || s.closed {
		return
	}
	n, count := s.m.next.Add(1), uint64(len(s.m.pacers))
	s.pacer, s.slot = s.m.pacers[n%count], int(n/count%slots)
	s.pacer.mu.Lock()
	s.pacer.slots[s.slot][s] = struct{}{}
	s.pacer.mu.Unlock()
}

func (s *stream) send(buf []byte, w *window) {
	s.seq++
	s.ts += frame
	buf[0], buf[1] = 0x80, 0 // RTP version 2, payload type 0 (PCMU)
	binary.BigEndian.PutUint16(buf[2:], s.seq)
	binary.BigEndian.PutUint32(buf[4:], s.ts)
	binary.BigEndian.PutUint32(buf[8:], s.ssrc)
	payload := buf[rtpHeader:]
	now := clock()
	for i := range payload {
		payload[i] = 0xff // silence
	}
	if !s.silent {
		payload[0] = stampMagic
		for i := range 16 {
			payload[1+i] = 0x80 | byte(uint64(now)>>(60-4*i))&0x0f
		}
	}
	var err error
	switch {
	case s.web != nil:
		err = s.web.write(rtp.Header{Version: 2, SequenceNumber: s.seq, Timestamp: s.ts}, payload)
	case s.enc != nil:
		var sealed []byte
		if sealed, err = s.enc.EncryptRTP(nil, buf, nil); err == nil {
			_, err = s.conn.WriteToUDPAddrPort(sealed, s.peer)
		}
	default:
		_, err = s.conn.WriteToUDPAddrPort(buf, s.peer)
	}
	if err == nil && !s.queue.Load() && !s.silent && w != nil && now >= w.from && now < w.to {
		w.sent.Add(s.weight)
	}
}

func (s *stream) read() {
	buf := make([]byte, 2000)
	for {
		n, _, err := s.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		data := buf[:n]
		if n < rtpHeader || data[0]>>6 != 2 || (data[1] >= 192 && data[1] <= 223) {
			continue // not RTP
		}
		if s.dec != nil {
			if data, err = s.dec.DecryptRTP(nil, data, nil); err != nil {
				continue
			}
		}
		s.heard(data[rtpHeader:])
	}
}

// heard looks at the audio of one received packet.
func (s *stream) heard(payload []byte) {
	w := s.m.win.Load()
	if w == nil || len(payload) < stampLen {
		return
	}
	now := clock()
	if s.queue.Load() {
		if now >= w.from && now < w.to {
			w.queueRx.Add(1)
		}
		return
	}
	if payload[0] != stampMagic {
		return // not ours: silence, a tone or hold music
	}
	var stamp uint64
	for _, b := range payload[1:stampLen] {
		stamp = stamp<<4 | uint64(b&0x0f)
	}
	if t := int64(stamp); t >= w.from && t < w.to {
		w.received.Add(1)
		w.delay.add(now - t)
	}
}

func (s *stream) close() {
	s.once.Do(func() {
		s.mu.Lock()
		s.closed = true
		if s.pacer != nil {
			s.pacer.mu.Lock()
			delete(s.pacer.slots[s.slot], s)
			s.pacer.mu.Unlock()
		}
		s.mu.Unlock()
		if s.web != nil {
			_ = s.web.pc.Close()
			return
		}
		_ = s.conn.Close()
	})
}
