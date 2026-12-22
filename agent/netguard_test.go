package main

import (
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"
)

func TestIsLocal(t *testing.T) {
	nets := []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24"), netip.MustParsePrefix("2001:db8:1:447::/64")}
	for addr, want := range map[string]bool{
		"127.0.0.1": true, "::1": true, "192.168.1.40": true, "::ffff:192.168.1.40": true,
		"fe80::1%Wi-Fi": true, "2001:db8:1:447:3c63::1": true,
		"192.168.2.40": false, "10.0.0.5": false, "8.8.8.8": false, "::ffff:8.8.8.8": false,
		"2001:db8:1:448::1": false, "2606:4700::1111": false,
	} {
		if got := isLocal(netip.MustParseAddr(addr), nets); got != want {
			t.Errorf("%s: got %v, want %v", addr, got, want)
		}
	}
}

type fakeConn struct {
	net.Conn
	addr   string
	closed bool
}

func (c *fakeConn) RemoteAddr() net.Addr {
	return net.TCPAddrFromAddrPort(netip.MustParseAddrPort(c.addr))
}
func (c *fakeConn) Close() error { c.closed = true; return nil }

type fakeListener struct {
	net.Listener
	conns []*fakeConn
}

func (l *fakeListener) Accept() (net.Conn, error) {
	if len(l.conns) == 0 {
		return nil, errors.New("done")
	}
	c := l.conns[0]
	l.conns = l.conns[1:]
	return c, nil
}

func TestListenerDropsOutsiders(t *testing.T) {
	outside := &fakeConn{addr: "[2606:4700::1111]:5000"}
	inside := &fakeConn{addr: "127.0.0.1:5001"}
	l := &localListener{Listener: &fakeListener{conns: []*fakeConn{outside, inside}}}
	c, err := l.Accept()
	if err != nil || c.(*countedConn).Conn != net.Conn(inside) {
		t.Fatalf("got %v, %v; want the local connection", c, err)
	}
	if !outside.closed || l.refused.count != 1 {
		t.Fatal("the outside connection was not dropped")
	}
	if inside.closed {
		t.Fatal("the local connection was closed")
	}
	if c.Close(); !inside.closed {
		t.Fatal("closing doesn't reach the connection itself")
	}
}

func TestNetworkListIsRefreshed(t *testing.T) {
	ip := netip.MustParseAddr("203.0.113.9") // never a real network of this PC
	old := []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}
	l := &localListener{nets: old, readAt: time.Now()}
	if !l.allowed(ip) {
		t.Error("a list read just now should be used again")
	}
	l.readAt = time.Now().Add(-time.Minute)
	if l.allowed(ip) {
		t.Error("an old list must not let a device in")
	}
	readAt := time.Now()
	l.nets, l.readAt = nil, readAt
	if l.allowed(ip) || l.readAt == readAt {
		t.Error("a refusal must come from a fresh list")
	}
}
