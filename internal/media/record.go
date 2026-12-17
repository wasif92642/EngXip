package media

import (
	"bufio"
	"encoding/binary"
	"os"
	"sync"
	"time"
)

// Recorder writes a call to a stereo WAV file, one side per channel, so the
// two voices can be separated later (for example for transcription). Audio is
// streamed to disk, so memory does not grow with the length of the call.
type Recorder struct {
	mu      sync.Mutex
	f       *os.File
	w       *bufio.Writer
	start   time.Time
	side    [2][]int16
	buf     []byte // reused by flush
	written int    // samples per channel on disk
	closed  bool
}

// recorderLag is how long a side may arrive late and still be placed correctly.
const recorderLag = SampleRate

// recorderChunk is how much is encoded at a time: often enough to stream, not
// on every frame of every call.
const recorderChunk = SampleRate / 5

func NewRecorder(path string) (*Recorder, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	r := &Recorder{f: f, w: bufio.NewWriterSize(f, 32<<10), start: time.Now()}
	_, err = r.w.Write(wavHeader(2, 0))
	return r, err
}

// Write adds a frame heard from side 0 or 1.
func (r *Recorder) Write(side int, pcm []int16) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	now := int(time.Since(r.start).Seconds() * SampleRate)
	// Fill the gap if this side has been silent, keeping both sides in step.
	if gap := now - len(pcm) - (r.written + len(r.side[side])); gap > FrameSize*3 {
		r.side[side] = append(r.side[side], make([]int16, gap)...)
	}
	r.side[side] = append(r.side[side], pcm...)
	if to := now - recorderLag; to-r.written >= recorderChunk {
		r.flush(to)
	}
}

// flush writes samples up to position to, padding a side that has none.
func (r *Recorder) flush(to int) {
	n := to - r.written
	if n <= 0 {
		return
	}
	if cap(r.buf) < n*4 {
		r.buf = make([]byte, n*4)
	}
	buf := r.buf[:n*4]
	clear(buf)
	for ch := range 2 {
		k := min(n, len(r.side[ch]))
		for i := range k {
			binary.LittleEndian.PutUint16(buf[i*4+ch*2:], uint16(r.side[ch][i]))
		}
		// Moving the rest to the front keeps the same memory in use.
		r.side[ch] = r.side[ch][:copy(r.side[ch], r.side[ch][k:])]
	}
	_, _ = r.w.Write(buf) // a full disk surfaces in Close
	r.written += n
}

// Close finishes the file and returns the number of seconds recorded.
func (r *Recorder) Close() (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return r.written / SampleRate, nil
	}
	r.closed = true
	// Keep the real length of the call, including silence at the end.
	elapsed := int(time.Since(r.start).Seconds() * SampleRate)
	r.flush(max(elapsed, r.written+max(len(r.side[0]), len(r.side[1]))))
	err := r.w.Flush()
	if err == nil {
		_, err = r.f.WriteAt(wavHeader(2, r.written*4), 0)
	}
	if cerr := r.f.Close(); err == nil {
		err = cerr
	}
	return r.written / SampleRate, err
}

func wavHeader(channels, size int) []byte {
	h := make([]byte, 44)
	copy(h, "RIFF")
	binary.LittleEndian.PutUint32(h[4:], uint32(36+size))
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], 1) // PCM
	binary.LittleEndian.PutUint16(h[22:], uint16(channels))
	binary.LittleEndian.PutUint32(h[24:], SampleRate)
	binary.LittleEndian.PutUint32(h[28:], uint32(SampleRate*2*channels))
	binary.LittleEndian.PutUint16(h[32:], uint16(2*channels))
	binary.LittleEndian.PutUint16(h[34:], 16)
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[40:], uint32(size))
	return h
}
