package main

// HTTPS on a home network. No public authority vouches for an address like
// 192.168.1.15, so the PC has its own: the phone installs its certificate once,
// and the PC signs a fresh one for its current addresses whenever they change.
//
// Installing an authority is a lot of trust, so this one says in its certificate
// that it only counts for home-network addresses and .local names, never for
// real websites, and its key is stored encrypted for this Windows user.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type authority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	host string // the PC's name, lower case

	mu      sync.Mutex
	leaf    *tls.Certificate
	ips     []net.IP // the addresses leaf is for
	checked time.Time
}

// loadAuthority reads the authority from dir, or makes one the first time. A
// file that can't be opened is an error, not a reason to make a new one: every
// phone would have to install it again.
func loadAuthority(dir string) (*authority, error) {
	host, _ := os.Hostname()
	a := &authority{host: strings.ToLower(host)}
	path := filepath.Join(dir, "authority.json")
	var file struct{ Cert, Key []byte } // Key is encrypted by Windows for this user
	b, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(b, &file); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		der, err := unprotect(file.Key)
		if err != nil {
			return nil, fmt.Errorf("%s can't be decrypted: %w", path, err)
		}
		if a.cert, err = x509.ParseCertificate(file.Cert); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if a.key, err = x509.ParseECPrivateKey(der); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		return a, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}

	if a.key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          newSerial(),
		Subject:               pkix.Name{CommonName: "Fingertip on " + host, Organization: []string{"Fingertip"}},
		NotBefore:             time.Now().Add(-24 * time.Hour),
		NotAfter:              time.Now().AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
		// Not marked critical: a phone that doesn't know one kind of limit would
		// otherwise refuse the certificate altogether.
		PermittedDNSDomains: []string{"local", "localhost"},
	}
	for _, n := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8", "::1/128"} {
		_, ipnet, _ := net.ParseCIDR(n)
		tmpl.PermittedIPRanges = append(tmpl.PermittedIPRanges, ipnet)
	}
	if file.Cert, err = x509.CreateCertificate(rand.Reader, tmpl, tmpl, a.key.Public(), a.key); err != nil {
		return nil, err
	}
	if a.cert, err = x509.ParseCertificate(file.Cert); err != nil {
		return nil, err
	}
	der, err := x509.MarshalECPrivateKey(a.key)
	if err != nil {
		return nil, err
	}
	if file.Key, err = protect(der); err != nil {
		return nil, err
	}
	b, _ = json.Marshal(file)
	return a, writeWhole(path, b)
}

func newSerial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	return n
}

// writeWhole replaces a file in one step, so a crash can't leave half of it.
func writeWhole(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// certificate is the one to show now. The PC's addresses are looked up at most
// every 5 seconds.
func (a *authority) certificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.leaf != nil && time.Since(a.checked) < 5*time.Second {
		return a.leaf, nil
	}
	ips := []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
	for _, ip := range lanIPs() {
		ips = append(ips, ip.ip)
	}
	a.checked = time.Now()
	if a.leaf != nil && slices.EqualFunc(ips, a.ips, net.IP.Equal) && time.Until(a.leaf.Leaf.NotAfter) > 30*24*time.Hour {
		return a.leaf, nil
	}
	leaf, err := a.sign(ips)
	if err != nil {
		log.Printf("certificate: %v", err)
		return nil, err
	}
	a.leaf, a.ips = leaf, ips
	return leaf, nil
}

func (a *authority) sign(ips []net.IP) (*tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: newSerial(),
		Subject:      pkix.Name{CommonName: a.host + ".local"},
		NotBefore:    time.Now().Add(-24 * time.Hour),
		NotAfter:     time.Now().AddDate(0, 0, 365), // iPhones refuse more than 825 days
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{a.host + ".local", "localhost"},
		IPAddresses:  ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.cert, key.Public(), a.key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	return &tls.Certificate{Certificate: [][]byte{der, a.cert.Raw}, PrivateKey: key, Leaf: leaf}, err
}
