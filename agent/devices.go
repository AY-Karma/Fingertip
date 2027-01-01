package main

// The paired phones, as the window on the PC shows them.

import (
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"
)

type pairedPhone struct {
	Name  string
	Hash  string // of its key; says which one to unpair
	Added time.Time
	Until time.Time
}

// phones lists the phones that may connect, the newest first.
func (p *pairing) phones() []pairedPhone {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []pairedPhone
	for _, d := range slices.Backward(p.devices) {
		if !d.expired() {
			out = append(out, pairedPhone{d.Name, d.Hash, d.Added, d.Added.Add(pairedFor)})
		}
	}
	return out
}

// unpair forgets one phone and ends its connection. If that can't be saved the
// phone stays paired, so the window never promises more than is true.
func (p *pairing) unpair(hash string) error {
	p.mu.Lock()
	old := p.devices
	p.devices = slices.DeleteFunc(slices.Clone(old), func(d device) bool { return d.Hash == hash })
	err := p.save()
	if err != nil {
		p.devices = old
	}
	p.mu.Unlock()
	if err == nil && connectedPhone() == hash {
		closeCurrent("unpaired at the PC")
	}
	return err
}

// Which phone the current session belongs to. A session doesn't know that itself.
var lastOffer struct {
	sync.Mutex
	session int
	hash    string
}

// noteOffer remembers who an answered offer came from. handleOffer names the
// session in a header, and only when it worked.
func noteOffer(h http.Header, key string) {
	id, err := strconv.Atoi(h.Get("X-Session"))
	if err != nil {
		return
	}
	lastOffer.Lock()
	defer lastOffer.Unlock()
	if id > lastOffer.session {
		lastOffer.session, lastOffer.hash = id, hashKey(key)
	}
}

// connectedPhone is the hash of the connected phone's key, or "".
func connectedPhone() string {
	curMu.Lock()
	id := 0
	if cur != nil {
		id = cur.id
	}
	curMu.Unlock()
	lastOffer.Lock()
	defer lastOffer.Unlock()
	if id == 0 || id != lastOffer.session {
		return ""
	}
	return lastOffer.hash
}
