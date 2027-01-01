package main

// Looking things up for the connection check. Everything here only reads.

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"fingertip/internal/firewall"

	"golang.org/x/sys/windows"
)

var (
	iphlpapi               = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetExtendedTCP     = iphlpapi.NewProc("GetExtendedTcpTable")
	procGetExtendedUDP     = iphlpapi.NewProc("GetExtendedUdpTable")
	procGetBestInterface   = iphlpapi.NewProc("GetBestInterface")
	procSysFreeString      = windows.NewLazySystemDLL("oleaut32.dll").NewProc("SysFreeString")
	clsidNetworkList       = windows.GUID{Data1: 0xDCB00C01, Data2: 0x570F, Data3: 0x4A9B, Data4: [8]byte{0x8D, 0x69, 0x19, 0x9F, 0xDB, 0xA5, 0x72, 0x3B}}
	iidNetworkListManager  = windows.GUID{Data1: 0xDCB00000, Data2: 0x570F, Data3: 0x4A9B, Data4: [8]byte{0x8D, 0x69, 0x19, 0x9F, 0xDB, 0xA5, 0x72, 0x3B}}
	wtsapi32               = windows.NewLazySystemDLL("wtsapi32.dll")
	procWTSQuerySession    = wtsapi32.NewProc("WTSQuerySessionInformationW")
	procWTSFreeMemory      = wtsapi32.NewProc("WTSFreeMemory")
	processID              = uint32(os.Getpid())
	vpnWords               = []string{"vpn", "wireguard", "wintun", "tap-windows", "nordlynx", "openvpn", "anyconnect", "fortinet", "globalprotect", "warp"}
	errNoNetworkConnection = errors.New("no network connection")
)

// adapter is what the check needs from one network adapter.
type adapter struct {
	index      uint32
	guid       string
	name, desc string
	kind       uint32
}

func adapters() (out []adapter) {
	size := uint32(16 << 10)
	for range 3 {
		buf := make([]byte, size)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		err := windows.GetAdaptersAddresses(windows.AF_INET, windows.GAA_FLAG_SKIP_ANYCAST|windows.GAA_FLAG_SKIP_MULTICAST|windows.GAA_FLAG_SKIP_DNS_SERVER, 0, first, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW {
			continue
		}
		if err != nil {
			return nil
		}
		for a := first; a != nil; a = a.Next {
			out = append(out, adapter{a.IfIndex, windows.BytePtrToString(a.AdapterName),
				windows.UTF16PtrToString(a.FriendlyName), windows.UTF16PtrToString(a.Description), a.IfType})
		}
		return out
	}
	return nil
}

// vpnName is the adapter's name if it is a VPN. Tailscale isn't counted: it
// leaves the local network alone.
func vpnName(a adapter) string {
	text := strings.ToLower(a.name + " " + a.desc)
	if strings.Contains(text, "tailscale") {
		return ""
	}
	const ppp, tunnel = 23, 131
	for _, w := range vpnWords {
		if strings.Contains(text, w) {
			return a.name
		}
	}
	if a.kind == ppp || a.kind == tunnel {
		return a.name
	}
	return ""
}

// internetAdapter is the index of the adapter that internet traffic leaves by.
// It only asks the routing table; nothing is sent.
func internetAdapter() uint32 {
	addr := [4]byte{1, 1, 1, 1}
	var index uint32
	procGetBestInterface.Call(uintptr(*(*uint32)(unsafe.Pointer(&addr))), uintptr(unsafe.Pointer(&index)))
	return index
}

// comMethod calls a method that sits further down than comObject.call reaches.
//
//go:uintptrescapes
func comMethod(o *comObject, method int, args ...uintptr) error {
	fn := *(*uintptr)(unsafe.Add(unsafe.Pointer(o.vtbl), method*int(unsafe.Sizeof(uintptr(0)))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return hresult(r)
}

// networkOf asks Windows for the name and kind (Public, Private) of the network
// on an adapter.
func networkOf(guid string) (name string, kind firewall.Profile, err error) {
	want, err := windows.GUIDFromString(guid)
	if err != nil {
		return "", "", err
	}
	runtime.LockOSThread() // COM is set up per thread
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err == nil || err == syscall.Errno(windows.S_FALSE) {
		defer windows.CoUninitialize()
	}
	var list, conns *comObject
	r, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidNetworkList)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidNetworkListManager)), uintptr(unsafe.Pointer(&list)))
	if err := hresult(r); err != nil {
		return "", "", err
	}
	defer list.release()
	const ( // positions in the interfaces' tables
		listConnections   = 9
		enumNext          = 8
		connectionNetwork = 7
		connectionAdapter = 12
		networkName       = 7
		networkCategory   = 18
	)
	if err := comMethod(list, listConnections, uintptr(unsafe.Pointer(&conns))); err != nil {
		return "", "", err
	}
	defer conns.release()
	for {
		var c, n *comObject
		var got uint32
		if err := comMethod(conns, enumNext, 1, uintptr(unsafe.Pointer(&c)), uintptr(unsafe.Pointer(&got))); err != nil || got == 0 || c == nil {
			return "", "", errNoNetworkConnection
		}
		var id windows.GUID
		err := comMethod(c, connectionAdapter, uintptr(unsafe.Pointer(&id)))
		if err != nil || id != want {
			c.release()
			continue
		}
		err = comMethod(c, connectionNetwork, uintptr(unsafe.Pointer(&n)))
		c.release()
		if err != nil {
			return "", "", err
		}
		defer n.release()
		var text *uint16
		if comMethod(n, networkName, uintptr(unsafe.Pointer(&text))) == nil && text != nil {
			name = windows.UTF16PtrToString(text)
			procSysFreeString.Call(uintptr(unsafe.Pointer(text)))
		}
		var cat int32
		if err := comMethod(n, networkCategory, uintptr(unsafe.Pointer(&cat))); err != nil {
			return name, "", err
		}
		return name, map[int32]firewall.Profile{0: firewall.Public, 1: firewall.Private, 2: firewall.Domain}[cat], nil
	}
}

// portOwner is the process that listens on a port, or 0.
func portOwner(protocol, port int) uint32 {
	proc, class := procGetExtendedTCP, uintptr(3) // TCP_TABLE_OWNER_PID_LISTENER
	if protocol == 17 {
		proc, class = procGetExtendedUDP, 1 // UDP_TABLE_OWNER_PID
	}
	for _, family := range []uintptr{windows.AF_INET, windows.AF_INET6} {
		size := uint32(32 << 10)
		var buf []byte
		for range 5 {
			buf = make([]byte, size)
			r, _, _ := proc.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0, family, class, 0)
			if r == 0 {
				break
			}
			buf = nil
		}
		if pid := findOwner(buf, protocol, family == windows.AF_INET6, port); pid != 0 {
			return pid
		}
	}
	return 0
}

// findOwner reads the table that Windows returns: a count, then rows whose
// layout depends on the protocol and the kind of address.
func findOwner(table []byte, protocol int, v6 bool, port int) uint32 {
	if len(table) < 4 {
		return 0
	}
	row, portAt, pidAt := 24, 8, 20 // MIB_TCPROW_OWNER_PID
	switch {
	case protocol == 6 && v6:
		row, portAt, pidAt = 56, 20, 52
	case protocol == 17 && !v6:
		row, portAt, pidAt = 12, 4, 8
	case protocol == 17:
		row, portAt, pidAt = 28, 20, 24
	}
	le := func(b []byte) uint32 { return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24 }
	for i, n := 4, int(le(table)); n > 0 && i+row <= len(table); i, n = i+row, n-1 {
		r := table[i : i+row]
		if int(r[portAt])<<8|int(r[portAt+1]) == port { // network byte order
			return le(r[pidAt:])
		}
	}
	return 0
}

func processPath(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

// screenLocked is false when Windows doesn't say.
func screenLocked() bool {
	const currentSession, sessionInfoEx = ^uint32(0), 25
	var info *struct { // WTSINFOEXW, as far as needed
		level, _, session uint32
		state, flags      int32
	}
	var n uint32
	r, _, _ := procWTSQuerySession.Call(0, uintptr(currentSession), sessionInfoEx, uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&n)))
	if r == 0 || info == nil {
		return false
	}
	defer procWTSFreeMemory.Call(uintptr(unsafe.Pointer(info)))
	return n >= 20 && info.level == 1 && info.flags == 0
}

// seen remembers which devices came by, for the connection check. It does no
// more than note an address; whether that is a stranger is looked up later.
type seen struct {
	mu       sync.Mutex
	page     time.Time // a phone opened a page
	last     map[netip.Addr]time.Time
	locked   time.Time
	strange  time.Time
	hiddenAt map[string]time.Time // "Got it" was clicked
}

var visitors = seen{last: map[netip.Addr]time.Time{}, hiddenAt: map[string]time.Time{}}

// watchListener sits below localListener, which turns strangers away.
type watchListener struct{ net.Listener }

func (l watchListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		if ap, e := netip.ParseAddrPort(c.RemoteAddr().String()); e == nil {
			visitors.came(ap.Addr().Unmap().WithZone(""))
		}
	}
	return c, err
}

func (s *seen) came(ip netip.Addr) {
	if ip.IsLoopback() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.last) < 100 || !s.last[ip].IsZero() { // a flood of strangers mustn't fill the memory
		s.last[ip] = time.Now()
	}
}

func (s *seen) openedPage(remote string) {
	if ap, err := netip.ParseAddrPort(remote); err != nil || ap.Addr().Unmap().IsLoopback() {
		return
	}
	s.mu.Lock()
	s.page = time.Now()
	s.mu.Unlock()
}

func (s *seen) lockedOut() {
	s.mu.Lock()
	s.locked = time.Now()
	s.mu.Unlock()
}

func (s *seen) gotIt(id string) {
	s.mu.Lock()
	s.hiddenAt[id] = time.Now()
	s.mu.Unlock()
}

// fill puts in what came by in the last 10 minutes and wasn't clicked away.
func (s *seen) fill(f *facts, nets []netip.Prefix) {
	const recent = 10 * time.Minute
	s.mu.Lock()
	defer s.mu.Unlock()
	for ip, at := range s.last {
		if time.Since(at) > recent {
			delete(s.last, ip)
		} else if !isLocal(ip, nets) && at.After(s.strange) {
			s.strange = at
		}
	}
	show := func(at time.Time, id string) time.Time {
		if time.Since(at) > recent || !at.After(s.hiddenAt[id]) {
			return time.Time{}
		}
		return at
	}
	f.LockedOut, f.Stranger = show(s.locked, "locked"), show(s.strange, "stranger")
	f.Reached = show(s.page, "")
}

// gatherFacts takes about 30 ms, so it runs only while the window is open, and
// once at startup.
func gatherFacts() facts {
	var f facts
	if ips := lanIPs(); len(ips) > 0 {
		f.Network = true
		index := uint32(0)
		if ifc, err := net.InterfaceByName(ips[0].name); err == nil {
			index = uint32(ifc.Index)
		}
		internet := internetAdapter()
		for _, a := range adapters() {
			if a.index == index {
				f.NetworkName, f.Kind, _ = networkOf(a.guid)
			}
			if a.index == internet && a.index != index {
				f.VPN = vpnName(a)
			}
		}
		if f.Kind != "" {
			if st, err := firewall.Read(); err == nil {
				f.Firewall = st.Check(ownPath(), f.Kind, firewallNeeds(), firewall.Expand)
			}
		}
	}
	for _, n := range firewallNeeds() {
		if pid := portOwner(n.Protocol, n.Port); pid != 0 && pid != processID {
			f.TakenPort, f.TakenBy = n.Port, filepath.Base(processPath(pid))
			if f.TakenBy == "." {
				f.TakenBy = ""
			}
			break
		}
	}
	visitors.fill(&f, localPrefixes())
	f.Connected = phoneConnected()
	return f
}

var ownPath = sync.OnceValue(func() string {
	p, _ := os.Executable()
	return p
})
