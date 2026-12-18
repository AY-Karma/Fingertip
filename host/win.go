// PROTOTYPE - Windows-only helpers: SendInput tap, job object, self-signed TLS.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"log"
	"math/big"
	"net"
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32        = windows.NewLazySystemDLL("user32.dll")
	procSendInput = user32.NewProc("SendInput")
)

// INPUT{type=MOUSE, MOUSEINPUT} laid out for 64-bit Windows (40 bytes).
type mouseInput struct {
	typ       uint32
	_         uint32
	dx, dy    int32
	mouseData uint32
	flags     uint32
	time      uint32
	extra     uintptr
}

const (
	mouseeventfMove     = 0x0001
	mouseeventfLeftDown = 0x0002
	mouseeventfLeftUp   = 0x0004
	mouseeventfAbsolute = 0x8000
)

// tap moves to normalized (x,y) on the PRIMARY monitor and left-clicks.
// MOUSEEVENTF_ABSOLUTE without VIRTUALDESK maps 0..65535 onto the primary
// monitor, which is what ddagrab output_idx=0 captures (on a single-screen
// laptop VIRTUALDESK would be identical).
func tap(x, y float64) {
	clamp := func(v float64) int32 {
		if v < 0 {
			v = 0
		}
		if v > 1 {
			v = 1
		}
		return int32(v * 65535)
	}
	dx, dy := clamp(x), clamp(y)
	in := []mouseInput{
		{typ: 0, dx: dx, dy: dy, flags: mouseeventfMove | mouseeventfAbsolute},
		{typ: 0, dx: dx, dy: dy, flags: mouseeventfLeftDown | mouseeventfAbsolute},
		{typ: 0, dx: dx, dy: dy, flags: mouseeventfLeftUp | mouseeventfAbsolute},
	}
	n, _, err := procSendInput.Call(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
	if int(n) != len(in) {
		log.Printf("SendInput sent %d/%d: %v", n, len(in), err)
	}
}

var job windows.Handle

func init() {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return
	}
	job = h
}

// attachToJob: when the host exits (even if killed), Windows kills ffmpeg too.
func attachToJob(p *os.Process) {
	if job == 0 {
		return
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(p.Pid))
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(job, h); err != nil {
		log.Printf("job assign: %v", err)
	}
}

func selfSignedCert(ips []lanIP) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "phase0-prototype"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(30 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	for _, ip := range ips {
		tpl.IPAddresses = append(tpl.IPAddresses, ip.ip)
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

func tlsConfig(c tls.Certificate) *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{c}}
}
