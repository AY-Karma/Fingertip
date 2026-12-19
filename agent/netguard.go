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
	mu      sync.Mutex
	refused int
	lastLog time.Time
	nets    []netip.Prefix // used by Accept only
	readAt  time.Time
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
			return c, nil
		}
		c.Close()
		l.noteRefused(c.RemoteAddr().String())
	}
}

// noteRefused logs at most once a minute, so a scan can't fill the log.
func (l *localListener) noteRefused(addr string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refused++
	if time.Since(l.lastLog) > time.Minute {
		log.Printf("refused a device outside this network: %s (%d so far)", addr, l.refused)
		l.lastLog = time.Now()
	}
}
