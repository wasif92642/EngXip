package pbx

import (
	"net"
	"sync"
	"time"
)

// Which of our addresses reaches a peer is asked several times per call, and
// asking means creating a socket, plus a DNS lookup when the peer is a name.
// The answer is kept for a short time, so a change of routes is still noticed.
const (
	sourceTTL  = 10 * time.Second
	maxSources = 4096
)

type source struct {
	ip    string
	until time.Time
}

type sourceCache struct {
	mu sync.Mutex
	m  map[string]source
}

// to returns the local address packets to host are sent from.
func (c *sourceCache) to(host string) string {
	now := time.Now()
	c.mu.Lock()
	s, ok := c.m[host]
	c.mu.Unlock()
	if ok && now.Before(s.until) {
		return s.ip
	}
	// Not under the lock: resolving a name can take seconds.
	// A UDP "connection" sends nothing; it only asks the routing table.
	conn, err := net.Dial("udp4", net.JoinHostPort(host, "5060"))
	if err != nil {
		return "127.0.0.1" // not kept: it may work next time
	}
	defer conn.Close()
	ip := conn.LocalAddr().(*net.UDPAddr).IP.String()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= maxSources {
		c.m = map[string]source{} // peers may be many; do not grow for ever
	}
	c.m[host] = source{ip, now.Add(sourceTTL)}
	return ip
}
