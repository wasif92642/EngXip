package trace

import (
	"sync"
	"sync/atomic"

	"github.com/emiago/sipgo/sip"
)

// sipgo has one tracer for the whole process, in plain variables that its
// network goroutines read without a lock. They are therefore written only once,
// and Capture swaps the recorder behind them: tests start several PBXs in one
// process while the goroutines of the earlier ones are still running.
var (
	install sync.Once
	current atomic.Pointer[Recorder]
)

type forwarder struct{}

func (forwarder) SIPTraceRead(transport, laddr, raddr string, msg []byte) {
	current.Load().SIPTraceRead(transport, laddr, raddr, msg)
}

func (forwarder) SIPTraceWrite(transport, laddr, raddr string, msg []byte) {
	current.Load().SIPTraceWrite(transport, laddr, raddr, msg)
}

// Capture makes r receive the SIP messages of this process, in place of any
// recorder that captured them before.
func (r *Recorder) Capture() {
	current.Store(r)
	install.Do(func() {
		sip.SIPDebug = true
		sip.SIPDebugTracer(forwarder{})
	})
}
