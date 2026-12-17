package media

import (
	"context"
	"encoding/binary"
	"strings"
	"sync"
	"time"

	"github.com/pion/rtp"
)

// Leg is one side of a call's audio, whatever carries it.
type Leg interface {
	// Audio delivers received 20 ms frames. Frames are dropped while nobody reads.
	Audio() <-chan []int16
	// Pipe hands received frames to sink, on the goroutine that receives them,
	// instead of queueing them for Audio; a connected call then costs one
	// wake-up per packet instead of two. A frame is only valid until sink
	// returns. Pipe(nil) goes back to queueing, and returns only once sink is no
	// longer running.
	Pipe(sink func(pcm []int16))
	// Send transmits one 20 ms frame.
	Send(pcm []int16) error
	// DTMF delivers received digits.
	DTMF() <-chan rune
	SendDTMF(d rune) error
	// InjectDTMF reports a digit that arrived outside the media (SIP INFO).
	InjectDTMF(d rune)
	Stats() Stats
	Close() error
}

type Stats struct {
	Kind      string  `json:"kind"` // rtp, srtp or webrtc
	Codec     string  `json:"codec"`
	Remote    string  `json:"remote,omitempty"`
	RxPackets uint64  `json:"rx_packets"`
	TxPackets uint64  `json:"tx_packets"`
	Lost      uint64  `json:"lost"`
	JitterMS  float64 `json:"jitter_ms"`
}

// Diagnose describes what is wrong with a leg that carried a call for d.
func (s Stats) Diagnose(who string, d time.Duration) []string {
	var out []string
	if d < 2*time.Second {
		return nil
	}
	if s.RxPackets == 0 {
		out = append(out, who+": no audio was received (one-way audio). Check that the UDP media port range is open and that sip.external_ip is correct if this peer is outside your network.")
	}
	if total := s.RxPackets + s.Lost; total > 0 && float64(s.Lost)/float64(total) > 0.03 {
		out = append(out, who+": more than 3% of audio packets were lost on the way to the PBX.")
	}
	if s.JitterMS > 30 {
		out = append(out, who+": jitter above 30 ms; expect choppy audio.")
	}
	return out
}

const dtmfDigits = "0123456789*#ABCD"

// rxtx is the packet handling shared by the RTP and WebRTC legs.
type rxtx struct {
	audio chan []int16
	dtmf  chan rune
	ctx   context.Context
	stop  context.CancelFunc

	// sinkMu guards sink and the frames on their way out. It is taken before mu,
	// and mu is never held while sink runs: sink sends on another leg.
	sinkMu sync.Mutex
	sink   func([]int16)
	ready  [][]int16 // unpacked from the current packet
	frame  []int16   // reused while piping

	mu      sync.Mutex
	codec   string
	audioPT uint8
	dtmfPT  uint8
	stats   Stats

	// receive state
	pending []int16
	lastSeq uint16
	haveSeq bool
	lastEv  uint32
	transit float64
	jitter  float64
	start   time.Time

	// send state
	txMu     sync.Mutex
	seq      uint16
	ts       uint32
	ssrc     uint32
	lastSend time.Time
	marker   bool
}

func newRxTx(kind string) *rxtx {
	ctx, stop := context.WithCancel(context.Background())
	return &rxtx{
		audio: make(chan []int16, 25), dtmf: make(chan rune, 32), ctx: ctx, stop: stop,
		codec: "PCMU", stats: Stats{Kind: kind}, start: time.Now(),
		seq: uint16(randUint32()), ts: randUint32(), ssrc: randUint32(), marker: true,
		lastEv: ^uint32(0),
	}
}

func (r *rxtx) Audio() <-chan []int16 { return r.audio }
func (r *rxtx) DTMF() <-chan rune     { return r.dtmf }

func (r *rxtx) InjectDTMF(d rune) {
	if !strings.ContainsRune(dtmfDigits, d) {
		return
	}
	select {
	case r.dtmf <- d:
	default:
	}
}

func (r *rxtx) Stats() Stats {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.stats
	s.Codec = r.codec
	s.JitterMS = r.jitter / 8
	return s
}

// Drain discards buffered input, e.g. before recording starts.
func Drain(l Leg) {
	for {
		select {
		case <-l.Audio():
		case <-l.DTMF():
		default:
			return
		}
	}
}

func (r *rxtx) Pipe(sink func([]int16)) {
	r.sinkMu.Lock()
	defer r.sinkMu.Unlock()
	r.sink = sink
	for sink != nil {
		select {
		case f := <-r.audio:
			sink(f)
		default:
			return
		}
	}
}

func (r *rxtx) receive(p *rtp.Packet) {
	r.sinkMu.Lock()
	defer r.sinkMu.Unlock()
	r.ready = r.ready[:0]
	r.unpack(p)
	for _, f := range r.ready {
		if r.sink != nil {
			r.sink(f)
		} else {
			r.deliver(f)
		}
	}
}

// unpack counts a packet and leaves the audio frames it completes in ready. The
// caller holds sinkMu.
func (r *rxtx) unpack(p *rtp.Packet) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stats.RxPackets++
	if r.haveSeq {
		if gap := p.SequenceNumber - r.lastSeq; gap > 1 && gap < 1000 {
			r.stats.Lost += uint64(gap - 1)
		}
	}
	r.lastSeq, r.haveSeq = p.SequenceNumber, true

	if r.dtmfPT != 0 && p.PayloadType == r.dtmfPT {
		// RFC 4733: report a digit once, on its first end packet.
		if len(p.Payload) >= 4 && p.Payload[1]&0x80 != 0 && p.Timestamp != r.lastEv && int(p.Payload[0]) < len(dtmfDigits) {
			r.lastEv = p.Timestamp
			select {
			case r.dtmf <- rune(dtmfDigits[p.Payload[0]]):
			default:
			}
		}
		return
	}
	if p.PayloadType != r.audioPT {
		return
	}
	// Interarrival jitter, RFC 3550, in timestamp units.
	transit := time.Since(r.start).Seconds()*SampleRate - float64(p.Timestamp)
	if r.transit != 0 {
		d := transit - r.transit
		if d < 0 {
			d = -d
		}
		if d < 8000 {
			r.jitter += (d - r.jitter) / 16
		}
	}
	r.transit = transit

	// Peers may use 10, 20 or 30 ms packets; re-frame to 20 ms. A queued frame
	// is new memory, because the reader may keep it; a piped one is reused.
	// Nothing else is allocated here: this runs 50 times a second for every leg.
	if len(r.pending) == 0 && len(p.Payload) == FrameSize {
		var f []int16
		if r.sink == nil {
			f = make([]int16, 0, FrameSize)
		} else {
			if r.frame == nil {
				r.frame = make([]int16, 0, FrameSize)
			}
			f = r.frame[:0]
		}
		r.ready = append(r.ready, appendDecoded(f, r.codec, p.Payload))
		return
	}
	r.pending = appendDecoded(r.pending, r.codec, p.Payload)
	used := 0
	for ; len(r.pending)-used >= FrameSize; used += FrameSize {
		r.ready = append(r.ready, append([]int16(nil), r.pending[used:used+FrameSize]...))
	}
	r.pending = r.pending[:copy(r.pending, r.pending[used:])]
}

// deliver queues a received frame, dropping the oldest when nobody keeps up so
// that the audio stays current.
func (r *rxtx) deliver(f []int16) {
	select {
	case r.audio <- f:
	default:
		select {
		case <-r.audio:
		default:
		}
		select {
		case r.audio <- f:
		default:
		}
	}
}

// audioPacket fills p with the next packet of our stream, encoding pcm into
// buf, which may be nil or a buffer to reuse. The caller holds txMu.
func (r *rxtx) audioPacket(p *rtp.Packet, buf []byte, pcm []int16) {
	r.mu.Lock()
	codec, pt := r.codec, r.audioPT
	r.mu.Unlock()
	now := time.Now()
	if !r.lastSend.IsZero() {
		if gap := now.Sub(r.lastSend); gap > 60*time.Millisecond {
			r.ts += uint32(gap.Seconds() * SampleRate)
			r.marker = true
		}
	}
	r.lastSend = now
	r.seq++
	r.ts += uint32(len(pcm))
	*p = rtp.Packet{
		Header:  rtp.Header{Version: 2, PayloadType: pt, SequenceNumber: r.seq, Timestamp: r.ts, SSRC: r.ssrc, Marker: r.marker},
		Payload: appendG711(buf[:0], codec, pcm),
	}
	r.marker = false
}

// sendDTMF emits one RFC 4733 event of 160 ms through write.
func (r *rxtx) sendDTMF(d rune, write func(*rtp.Packet) error) error {
	ev := strings.IndexRune(dtmfDigits, d)
	r.mu.Lock()
	pt := r.dtmfPT
	r.mu.Unlock()
	if ev < 0 || pt == 0 {
		return nil
	}
	r.txMu.Lock()
	defer r.txMu.Unlock()
	ts := r.ts + FrameSize
	for i := 1; i <= 10; i++ {
		dur := uint16(min(i, 8) * FrameSize)
		payload := []byte{byte(ev), 10, 0, 0}
		if i >= 8 {
			payload[1] |= 0x80 // end, sent three times
		}
		binary.BigEndian.PutUint16(payload[2:], dur)
		r.seq++
		p := &rtp.Packet{
			Header:  rtp.Header{Version: 2, PayloadType: pt, SequenceNumber: r.seq, Timestamp: ts, SSRC: r.ssrc, Marker: i == 1},
			Payload: payload,
		}
		if err := write(p); err != nil {
			return err
		}
		if i < 8 {
			time.Sleep(20 * time.Millisecond)
		}
	}
	r.ts = ts + 8*FrameSize
	return nil
}

// Play sends pcm in real time. It returns the digit that interrupted it, if
// stopOnDigit is set, and stops when ctx ends.
func Play(ctx context.Context, l Leg, pcm []int16, stopOnDigit bool) (rune, error) {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	var digits <-chan rune
	if stopOnDigit {
		digits = l.DTMF()
	}
	for len(pcm) > 0 {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case d := <-digits:
			return d, nil
		case <-tick.C:
			f := make([]int16, FrameSize)
			pcm = pcm[copy(f, pcm):]
			if err := l.Send(f); err != nil {
				return 0, err
			}
		}
	}
	return 0, nil
}
