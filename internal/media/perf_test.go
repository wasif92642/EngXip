package media

import (
	"bytes"
	"math"
	"testing"
	"time"

	"github.com/pion/rtp"
)

// The encoders find the segment with bit arithmetic. Check every sample against
// the loop from the G.711 definition.
func TestG711EncodeAllSamples(t *testing.T) {
	ulaw := func(s int16) byte {
		v, sign := int(s), 0
		if v < 0 {
			v, sign = -v, 0x80
		}
		v = min(v, 32635) + 0x84
		exp := 7
		for mask := 0x4000; v&mask == 0 && exp > 0; mask >>= 1 {
			exp--
		}
		return ^byte(sign | exp<<4 | (v>>(exp+3))&0x0f)
	}
	alaw := func(s int16) byte {
		v, mask := int(s)>>3, byte(0xD5)
		if v < 0 {
			mask, v = 0x55, -v-1
		}
		seg := 0
		for end := 0x1F; seg < 8 && v > end; end = end<<1 | 1 {
			seg++
		}
		a := byte(seg << 4)
		if seg < 2 {
			a |= byte(v>>1) & 0x0f
		} else {
			a |= byte(v>>seg) & 0x0f
		}
		return a ^ mask
	}
	for i := math.MinInt16; i <= math.MaxInt16; i++ {
		s := int16(i)
		if got, want := ulawEncode(s), ulaw(s); got != want {
			t.Fatalf("u-law %d: %#x, want %#x", s, got, want)
		}
		if got, want := alawEncode(s), alaw(s); got != want {
			t.Fatalf("A-law %d: %#x, want %#x", s, got, want)
		}
	}
}

// Peers that send 10 or 30 ms packets must still be heard in 20 ms frames, and
// a frame must stay intact after later packets arrive.
func TestReceiveReframes(t *testing.T) {
	for _, size := range []int{80, 160, 240} {
		r := newRxTx("rtp")
		var sent []byte
		for i := range 12 {
			payload := make([]byte, size)
			for j := range payload {
				payload[j] = byte(0x80 + (i*size+j)%100)
			}
			sent = append(sent, payload...)
			r.receive(&rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(i), Timestamp: uint32(i * size)}, Payload: payload})
			clear(payload) // the caller reuses its buffer
		}
		var got []byte
		for len(r.audio) > 0 {
			f := <-r.audio
			if len(f) != FrameSize {
				t.Fatalf("%d byte packets: frame of %d samples", size, len(f))
			}
			got = append(got, encodeG711("PCMU", f)...)
		}
		want := sent[:len(sent)/FrameSize*FrameSize]
		if !bytes.Equal(got, want) {
			t.Fatalf("%d byte packets: %d samples came out changed or missing (want %d)", size, len(got), len(want))
		}
	}
}

// Audio between two legs on loopback, with and without SRTP.
func TestRTPLegsExchangeAudio(t *testing.T) {
	for _, secure := range []bool{false, true} {
		a, err := NewRTP("127.0.0.1", 44000, 44100)
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close()
		b, err := NewRTP("127.0.0.1", 44000, 44100)
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		offer, err := ParseSDP(a.Offer(nil, secure))
		if err != nil {
			t.Fatal(err)
		}
		sdp, err := b.Answer(offer, nil, secure)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := ParseSDP(sdp)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.SetAnswer(answer); err != nil {
			t.Fatal(err)
		}
		// Several frames, to catch a send or receive buffer reused too early.
		var want [][]byte
		for i := range 5 {
			pcm := Tone(20, 300+100*float64(i))
			want = append(want, encodeG711("PCMU", pcm))
			if err := a.Send(pcm); err != nil {
				t.Fatal(err)
			}
		}
		var got [][]int16
		for len(got) < len(want) {
			select {
			case f := <-b.Audio():
				got = append(got, f)
			case <-time.After(2 * time.Second):
				t.Fatalf("secure=%v: %d of %d frames arrived", secure, len(got), len(want))
			}
		}
		for i, f := range got {
			if !bytes.Equal(encodeG711("PCMU", f), want[i]) {
				t.Fatalf("secure=%v: frame %d differs", secure, i)
			}
		}
		if s := b.Stats(); s.RxPackets != 5 || s.Lost != 0 || (s.Kind == "srtp") != secure {
			t.Fatalf("secure=%v: %+v", secure, s)
		}
	}
}

func BenchmarkReceive(b *testing.B) {
	r := newRxTx("rtp")
	p := &rtp.Packet{Payload: make([]byte, FrameSize)}
	b.ReportAllocs()
	for b.Loop() {
		p.SequenceNumber++
		p.Timestamp += FrameSize
		r.receive(p)
		<-r.audio
	}
}

func BenchmarkSend(b *testing.B) {
	a, err := NewRTP("127.0.0.1", 44100, 44200)
	if err != nil {
		b.Fatal(err)
	}
	defer a.Close()
	d, err := ParseSDP(a.Offer(nil, false))
	if err != nil {
		b.Fatal(err)
	}
	if err := a.SetAnswer(d); err != nil { // to itself
		b.Fatal(err)
	}
	pcm := Tone(20, 440)
	b.ReportAllocs()
	for b.Loop() {
		if err := a.Send(pcm); err != nil {
			b.Fatal(err)
		}
	}
}
