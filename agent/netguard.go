package main

// Only devices on the PC's own network may talk to Fingertip. Home PCs often
// have public IPv6 addresses, so without this the page could be reachable from
// the internet even though no router port was opened.

import (
	"log"
	"net"
	"net/netip"
	"sync"
	"time"
)

// localPrefixes lists the networks the PC is directly connected to.
func localPrefixes() []netip.Prefix {
	var out []netip.Prefix
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(n.IP)
		if !ok {
			continue
		}
		ip = ip.Unmap()
		bits, _ := n.Mask.Size()
		switch {
		case ip.IsLoopback() || ip.IsLinkLocalUnicast():
			continue // isLocal always allows these
		case ip.Is4() && !ip.IsPrivate():
			continue // a public IPv4 subnet is the provider's, not the home's
		case tsRange6.Contains(ip):
			continue // a Tailscale network isn't the home's either (tailscale.go)
		case ip.Is6():
			bits = 64 // a home network is a /64; Windows can report single addresses as /128
		}
		if p, err := ip.Prefix(bits); err == nil {
			out = append(out, p)
		}
	}
	return out
}

func isLocal(ip netip.Addr, nets []netip.Prefix) bool {
	ip = ip.Unmap().WithZone("")
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return true
	}
	for _, p := range nets {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// localListener drops connections from outside the PC's network before
// anything is read from them.
type localListener struct {
	net.Listener
	refused rareLog
	crowded rareLog
	nets    []netip.Prefix // used by Accept only
	readAt  time.Time
	mu      sync.Mutex
	open    map[netip.Addr]int // connections per device
}

// maxConns is per device, so one that opens many can't keep the phone out.
// Browsers use about 6.
const maxConns = 50

// countedConn tells the listener when it's closed.
type countedConn struct {
	net.Conn
	closed func()
}

func (c *countedConn) Close() error {
	c.closed()
	return c.Conn.Close()
}

// CloseWrite is how net/http lets an error message arrive before it hangs up.
func (c *countedConn) CloseWrite() error {
	if t, ok := c.Conn.(*net.TCPConn); ok {
		return t.CloseWrite()
	}
	return nil
}

// count wraps c, or returns nil if ip has too many connections already.
func (l *localListener) count(c net.Conn, ip netip.Addr) net.Conn {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.open[ip] >= maxConns {
		return nil
	}
	if l.open == nil {
		l.open = map[netip.Addr]int{}
	}
	l.open[ip]++
	return &countedConn{c, sync.OnceFunc(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.open[ip]--; l.open[ip] == 0 {
			delete(l.open, ip)
		}
	})}
}

// allowed checks a device against the PC's networks. Reading those takes about
// 8 ms, and opening the page makes several connections, so a "yes" may come from
// a list up to 5 seconds old. A "no" never does: the PC's addresses change.
func (l *localListener) allowed(ip netip.Addr) bool {
	if time.Since(l.readAt) < 5*time.Second && isLocal(ip, l.nets) {
		return true
	}
	l.nets, l.readAt = localPrefixes(), time.Now()
	return isLocal(ip, l.nets)
}

func (l *localListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		ap, err := netip.ParseAddrPort(c.RemoteAddr().String())
		if err == nil && l.allowed(ap.Addr()) {
			if cc := l.count(c, ap.Addr()); cc != nil {
				return cc, nil
			}
			c.Close()
			l.crowded.note("too many connections from one device", ap.Addr().String())
			continue
		}
		c.Close()
		l.refused.note("refused a device outside this network", c.RemoteAddr().String())
	}
}

// rareLog logs something at most once a minute, so nobody can fill the log.
type rareLog struct {
	mu    sync.Mutex
	count int
	last  time.Time
}

func (r *rareLog) note(what, who string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.count++
	if time.Since(r.last) > time.Minute {
		log.Printf("%s: %s (%d so far)", what, who, r.count)
		r.last = time.Now()
	}
}
