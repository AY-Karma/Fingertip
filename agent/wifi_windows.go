package main

import (
	"errors"
	"log"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
	"golang.org/x/sys/windows"
)

// Wi-Fi priority. Packets marked as video get their own queue and shorter waits
// on the air, so other traffic and busy neighbours delay them less. That matters
// most on 2.4 GHz. Windows ignores a program that marks its own packets and
// wants this service (qWAVE) asked instead. It needs no administrator rights.

var (
	qwave                = windows.NewLazySystemDLL("qwave.dll")
	procQOSCreateHandle  = qwave.NewProc("QOSCreateHandle")
	procQOSCloseHandle   = qwave.NewProc("QOSCloseHandle")
	procQOSAddSocket     = qwave.NewProc("QOSAddSocketToFlow")
	qosTrafficAudioVideo = uintptr(3)
	qosNonAdaptiveFlow   = uintptr(2)
	mediaConnsMu         sync.Mutex
	mediaConns           []*mediaConn // the media sockets open now, one per address
)

// mediaNet is the normal network, but remembers the media sockets it opens.
type mediaNet struct{ *stdnet.Net }

func newMediaNet() (*mediaNet, error) {
	n, err := stdnet.NewNet()
	if err != nil {
		return nil, err
	}
	mediaConnsMu.Lock()
	mediaConns = nil // the previous ones are closed by now
	mediaConnsMu.Unlock()
	return &mediaNet{n}, nil
}

func (n *mediaNet) ListenUDP(network string, addr *net.UDPAddr) (transport.UDPConn, error) {
	c, err := net.ListenUDP(network, addr)
	if err != nil {
		return nil, err
	}
	mediaConnsMu.Lock()
	m := &mediaConn{UDPConn: c}
	mediaConns = append(mediaConns, m)
	mediaConnsMu.Unlock()
	return m, nil
}

// mediaConn is a media socket that survives bad packets. Pion closes a socket
// for good on any read error, and Windows reports one for a packet over 8 KB. So
// one such packet, from any device on the network, would stop every phone from
// connecting until Fingertip was restarted.
type mediaConn struct {
	*net.UDPConn
	last atomic.Pointer[netip.AddrPort] // where the newest packet went
}

func (c *mediaConn) ReadFrom(b []byte) (n int, from net.Addr, err error) {
	for {
		if n, from, err = c.UDPConn.ReadFrom(b); !skipReadError(err) {
			return n, from, err
		}
	}
}

// ReadFromAddrPort and WriteToAddrPort are what Pion uses when they exist: they
// make no garbage for each packet.
func (c *mediaConn) ReadFromAddrPort(b []byte) (n int, from netip.AddrPort, err error) {
	for {
		if n, from, err = c.ReadFromUDPAddrPort(b); !skipReadError(err) {
			return n, from, err
		}
	}
}

func (c *mediaConn) WriteToAddrPort(b []byte, to netip.AddrPort) (int, error) {
	if l := c.last.Load(); l == nil || *l != to {
		now := to // to itself would become garbage for each packet
		c.last.Store(&now)
	}
	return c.WriteToUDPAddrPort(b, to)
}

// skipReadError reports whether to read again after err: always, unless the
// socket was closed or a deadline passed.
func skipReadError(err error) bool {
	var ne net.Error
	if err == nil || errors.Is(err, net.ErrClosed) || (errors.As(err, &ne) && ne.Timeout()) {
		return false
	}
	if !errors.Is(err, windows.WSAEMSGSIZE) {
		time.Sleep(10 * time.Millisecond) // an error that stays mustn't keep the CPU busy
	}
	return true
}

// sentTo is the address that packets from local to this port go to. An iPhone may
// give a made-up name (something.local) instead of its address, and when the Wi-Fi
// is slow that name is all the connection knows.
func sentTo(local net.IP, port int) net.IP {
	for _, c := range mediaConns {
		if a, ok := c.LocalAddr().(*net.UDPAddr); ok && a.IP.Equal(local) {
			if l := c.last.Load(); l != nil && int(l.Port()) == port {
				return l.Addr().Unmap().AsSlice()
			}
		}
	}
	return nil
}

// prioritize marks everything sent from local to the phone as video until the
// returned function is called. If it fails, the stream simply runs unmarked.
func prioritize(local, phone *net.UDPAddr) (stop func()) {
	stop = func() {}
	if procQOSCreateHandle.Find() != nil {
		return stop
	}
	mediaConnsMu.Lock()
	defer mediaConnsMu.Unlock()
	if phone.IP == nil {
		phone.IP = sentTo(local.IP, phone.Port)
	}
	to := phone.IP.To4()
	if to == nil {
		log.Printf("Wi-Fi priority off: the phone's address isn't known")
		return stop
	}
	for _, c := range mediaConns {
		if a, ok := c.LocalAddr().(*net.UDPAddr); !ok || !a.IP.Equal(local.IP) {
			continue
		}
		rc, err := c.SyscallConn()
		if err != nil {
			return stop
		}
		version := [2]uint16{1, 0}
		var h uintptr
		if r, _, err := procQOSCreateHandle.Call(uintptr(unsafe.Pointer(&version)), uintptr(unsafe.Pointer(&h))); r == 0 {
			log.Printf("Wi-Fi priority not available: %v", err)
			return stop
		}
		sa := syscall.RawSockaddrInet4{Family: syscall.AF_INET}
		port := (*[2]byte)(unsafe.Pointer(&sa.Port))
		port[0], port[1] = byte(phone.Port>>8), byte(phone.Port)
		copy(sa.Addr[:], to)
		var flow uint32
		ok := false
		rc.Control(func(fd uintptr) {
			r, _, err := procQOSAddSocket.Call(h, fd, uintptr(unsafe.Pointer(&sa)), qosTrafficAudioVideo, qosNonAdaptiveFlow, uintptr(unsafe.Pointer(&flow)))
			if ok = r != 0; !ok {
				log.Printf("Wi-Fi priority not available: %v", err)
			}
		})
		if !ok {
			procQOSCloseHandle.Call(h)
			return stop
		}
		log.Printf("Wi-Fi priority on for %s", phone.IP)
		return func() { procQOSCloseHandle.Call(h) } // ends the flow too
	}
	return stop
}

// prioritize marks this session's packets once it's known which way they go.
func (s *session) prioritize() {
	sctp := s.pc.SCTP()
	if sctp == nil || sctp.Transport() == nil {
		return
	}
	pair, err := sctp.Transport().ICETransport().GetSelectedCandidatePair()
	if err != nil || pair == nil {
		return
	}
	stop := prioritize(&net.UDPAddr{IP: net.ParseIP(pair.Local.Address)},
		&net.UDPAddr{IP: net.ParseIP(pair.Remote.Address), Port: int(pair.Remote.Port)})
	s.mu.Lock()
	closed := s.closed
	if !closed {
		s.unprioritize = stop
	}
	s.mu.Unlock()
	if closed {
		stop()
	}
}

// linkMbps is the speed at which the PC's network link to the phone sends now,
// or 0 if Windows doesn't say. ip is the PC's address on that network, IPv4 or
// IPv6 (iPhones often load the page over IPv6).
func linkMbps(ip net.IP) float64 {
	family := uint32(windows.AF_INET6)
	if ip.To4() != nil {
		family = windows.AF_INET
	}
	size := uint32(16 << 10)
	for range 3 {
		buf := make([]byte, size)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(family, windows.GAA_FLAG_SKIP_ANYCAST|windows.GAA_FLAG_SKIP_MULTICAST|
			windows.GAA_FLAG_SKIP_DNS_SERVER|windows.GAA_FLAG_SKIP_FRIENDLY_NAME, 0, first, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW {
			continue
		}
		if err != nil {
			return 0
		}
		for a := first; a != nil; a = a.Next {
			for u := a.FirstUnicastAddress; u != nil; u = u.Next {
				if u.Address.IP().Equal(ip) && a.TransmitLinkSpeed != ^uint64(0) {
					return float64(a.TransmitLinkSpeed) / 1e6
				}
			}
		}
		return 0
	}
	return 0
}
