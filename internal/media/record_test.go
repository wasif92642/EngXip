package media

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Both sides of a long recording land in their own channel, in order, and the
// recorder settles into reusing its memory.
func TestRecorder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "call.wav")
	r, err := NewRecorder(path)
	if err != nil {
		t.Fatal(err)
	}
	const frames = 500 // ten seconds
	var pcm [FrameSize]int16
	n := 0
	write := func() {
		r.start = r.start.Add(-20 * time.Millisecond) // the call gets older
		for side, sign := range []int16{1, -1} {
			for i := range pcm {
				pcm[i] = sign * int16(n*FrameSize+i+1)
			}
			r.Write(side, pcm[:])
		}
		n++
	}
	for range frames / 2 {
		write()
	}
	if a := testing.AllocsPerRun(frames/2-1, write); a >= 1 {
		t.Errorf("a frame allocates %.0f times", a)
	}
	seconds, err := r.Close()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data := b[len(wavHeader(2, 0)):]
	if seconds < 10 || len(data) < frames*FrameSize*4 {
		t.Fatalf("recording too short: %ds, %d bytes", seconds, len(data))
	}
	for i := range frames * FrameSize {
		left := int16(binary.LittleEndian.Uint16(data[i*4:]))
		right := int16(binary.LittleEndian.Uint16(data[i*4+2:]))
		if want := int16(i + 1); left != want || right != -want {
			t.Fatalf("sample %d is %d and %d, want %d and %d", i, left, right, want, -want)
		}
	}
}
