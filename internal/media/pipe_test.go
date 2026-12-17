package media

import (
	"testing"

	"github.com/pion/rtp"
)

// Piping hands over what was queued and then every new frame, in order, and
// stops for good when undone.
func TestPipe(t *testing.T) {
	r := newRxTx("rtp")
	packet := func(seq uint16) *rtp.Packet {
		payload := appendG711(nil, "PCMU", make([]int16, FrameSize))
		payload[0] = byte(0x80 + seq) // tells the frames apart
		return &rtp.Packet{Header: rtp.Header{SequenceNumber: seq, Timestamp: uint32(seq) * FrameSize}, Payload: payload}
	}
	first := func(seq uint16) int16 { return appendDecoded(nil, "PCMU", packet(seq).Payload)[0] }

	r.receive(packet(1))
	var got []int16
	r.Pipe(func(f []int16) { got = append(got, f[0]) })
	r.receive(packet(2))
	r.receive(packet(3))
	r.Pipe(nil)
	r.receive(packet(4))

	if len(got) != 3 || got[0] != first(1) || got[1] != first(2) || got[2] != first(3) {
		t.Fatalf("piped %v", got)
	}
	select {
	case f := <-r.Audio():
		if f[0] != first(4) {
			t.Fatalf("queued the wrong frame: %v", f[0])
		}
	default:
		t.Fatal("nothing queued after the pipe was undone")
	}
}

func BenchmarkReceivePiped(b *testing.B) {
	r := newRxTx("rtp")
	r.Pipe(func([]int16) {})
	p := &rtp.Packet{Payload: make([]byte, FrameSize)}
	b.ReportAllocs()
	for b.Loop() {
		p.SequenceNumber++
		r.receive(p)
	}
}
