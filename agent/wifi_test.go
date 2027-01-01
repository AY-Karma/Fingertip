package main

import (
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"
)

// One packet too large for the reader must not end the media socket (Pion
// closes it on any read error), and closing it must still end the read.
func TestMediaConnSkipsBadPackets(t *testing.T) {
	n, err := newMediaNet()
	if err != nil {
		t.Fatal(err)
	}
	reads := map[string]func(c *mediaConn, b []byte) (int, error){
		"ReadFrom":         func(c *mediaConn, b []byte) (int, error) { n, _, err := c.ReadFrom(b); return n, err },
		"ReadFromAddrPort": func(c *mediaConn, b []byte) (int, error) { n, _, err := c.ReadFromAddrPort(b); return n, err },
	}
	for name, read := range reads {
		u, err := n.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		c := u.(*mediaConn)
		to := netip.MustParseAddrPort(c.LocalAddr().String())
		c.WriteToAddrPort(make([]byte, 9000), to)
		c.WriteToAddrPort([]byte("ok"), to)
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		b := make([]byte, 8192)
		if got, err := read(c, b); err != nil || string(b[:got]) != "ok" {
			t.Errorf("%s after a 9000-byte packet: %d bytes, %v; want the next packet", name, got, err)
		}
		c.SetReadDeadline(time.Now())
		if _, err := read(c, b); err == nil {
			t.Errorf("%s: no error after the deadline", name)
		}
		c.SetReadDeadline(time.Time{})
		c.Close()
		if _, err := read(c, b); !errors.Is(err, net.ErrClosed) {
			t.Errorf("%s on a closed socket: %v", name, err)
		}
	}
}

// A phone that only gives a made-up name still gets its packets prioritized.
func TestPriorityWithoutAddress(t *testing.T) {
	n, err := newMediaNet()
	if err != nil {
		t.Fatal(err)
	}
	u, err := n.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	c, here := u.(*mediaConn), net.IPv4(127, 0, 0, 1)
	to := netip.MustParseAddrPort("127.0.0.1:40123")
	c.WriteToAddrPort([]byte("hello"), to)
	if got := sentTo(here, 40123); !got.Equal(here) {
		t.Errorf("the phone is at %v, want %v", got, here)
	}
	if got := sentTo(here, 40124); got != nil {
		t.Errorf("another port gives %v", got)
	}
	hello := []byte("hello")
	if got := testing.AllocsPerRun(100, func() { c.WriteToAddrPort(hello, to) }); got > 0 {
		t.Errorf("%v allocations for each packet", got)
	}
}
