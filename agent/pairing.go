package main

// Pairing: a new phone asks, someone at the PC allows it, and the phone gets a
// key of its own. The PC keeps only a hash of each key. No link or QR code holds
// a secret, so a photo of one is worth nothing.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

type device struct {
	Name  string    `json:"name"`
	Hash  string    `json:"hash"` // SHA-256 of its key
	Added time.Time `json:"added"`
	// The key this one renews. It stops working once the new one is used, not
	// before: the answer with the new key can get lost on its way to the phone.
	Renews string `json:"renews,omitempty"`
}

type pairing struct {
	path string
	ask  func(name, addr, code string) bool // asks the person at the PC

	mu      sync.Mutex
	devices []device
	req     *pairReq // one at a time
	refused int      // in a row
	quiet   time.Time
}

type pairReq struct {
	id, code, name string
	renews         string // the hash of the key the phone has now, if it's paired
	state          string // waiting, allowed or refused
	done           time.Time
}

const (
	collectWithin = time.Minute         // after "Yes", the phone has this long to pick up its key
	pairedFor     = 14 * 24 * time.Hour // then the phone must ask again, however often it is used
)

func (d device) expired() bool { return time.Since(d.Added) >= pairedFor }

func loadPairing(path string, forget bool, ask func(name, addr, code string) bool) (*pairing, error) {
	p := &pairing{path: path, ask: ask}
	if forget {
		return p, p.save()
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return p, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &p.devices)
	}
	return p, err
}

func (p *pairing) save() error {
	b, _ := json.MarshalIndent(p.devices, "", "  ")
	return writeWhole(p.path, b)
}

func hashKey(k string) string {
	h := sha256.Sum256([]byte(k))
	return hex.EncodeToString(h[:])
}

// check says whether a phone may connect. If not, expired tells whether it could
// before its pairing ran out. A connection that is already open isn't cut off.
func (p *pairing) check(key string) (ok, expired bool) {
	if key == "" {
		return false, false
	}
	h := hashKey(key) // comparing hashes gives nothing away about the key
	p.mu.Lock()
	defer p.mu.Unlock()
	i := slices.IndexFunc(p.devices, func(d device) bool { return d.Hash == h })
	if i < 0 {
		return false, false
	}
	if p.devices[i].expired() {
		return false, true
	}
	if old := p.devices[i].Renews; old != "" {
		p.devices[i].Renews = ""
		p.devices = slices.DeleteFunc(p.devices, func(d device) bool { return d.Hash == old })
		if err := p.save(); err != nil {
			log.Printf("could not save that a pairing was renewed: %v", err)
		}
	}
	return true, false
}

// daysLeft is how long key still works, in days, for the phone.
//
// Renewing takes a Yes at the PC, like pairing. A phone that renews itself while
// it's at home would never have to ask again, and neither would one that was
// stolen or whose key was copied. So the phone only reminds its owner while they
// are near the PC, and a renewed pairing lasts 14 days again. Somebody who is
// away for longer than that is locked out until someone at the PC clicks Yes.
func (p *pairing) daysLeft(key string) string {
	h := hashKey(key)
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, d := range p.devices {
		if d.Hash == h {
			return fmt.Sprintf("%.2f", (pairedFor-time.Since(d.Added)).Hours()/24)
		}
	}
	return "0"
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// ServeHTTP: POST starts a request, GET with its id asks how it went.
func (p *pairing) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Another website open in a browser can't send this header here, so it
	// can't make the question appear.
	id := r.Header.Get("X-Pair-Id")
	if id == "" {
		http.Error(w, "missing X-Pair-Id", http.StatusForbidden)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodPost:
		p.start(w, r)
	case http.MethodGet:
		p.collect(w, id)
	default:
		http.Error(w, "GET or POST only", http.StatusMethodNotAllowed)
	}
}

func (p *pairing) start(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.req != nil && p.req.state == "waiting" {
		http.Error(w, "Your PC is already asking about a phone. Answer that first.", http.StatusConflict)
		return
	}
	if wait := time.Until(p.quiet); wait > 0 {
		http.Error(w, fmt.Sprintf("The last request wasn't allowed. Try again in %d seconds.", int(wait.Seconds())+1), http.StatusTooManyRequests)
		return
	}
	renews := "" // a phone that is paired now and wants to stay so
	if h := hashKey(r.Header.Get("X-Pair-Key")); slices.ContainsFunc(p.devices, func(d device) bool { return d.Hash == h && !d.expired() }) {
		renews = h
	}
	n, _ := rand.Int(rand.Reader, big.NewInt(10000))
	q := &pairReq{id: randomHex(16), code: fmt.Sprintf("%04d", n), name: phoneKind(r.UserAgent()), state: "waiting", renews: renews}
	p.req = q
	addr, _, _ := net.SplitHostPort(r.RemoteAddr)
	log.Printf("pairing: %s at %s asks", q.name, addr)
	name, from := q.name, whereFrom(r)
	if renews != "" {
		name += ", already paired, wants another 14 days"
	}
	go func() {
		ok := p.ask(name, from, q.code)
		p.mu.Lock()
		defer p.mu.Unlock()
		q.done = time.Now()
		if ok {
			q.state, p.refused = "allowed", 0
			return
		}
		// Wait longer after each refusal, so nobody can flood the PC with questions.
		q.state = "refused"
		p.quiet = q.done.Add(min(time.Hour, 15*time.Second<<min(p.refused, 10)))
		p.refused++
		log.Print("pairing: not allowed")
	}()
	writeJSON(w, map[string]string{"id": q.id, "code": q.code})
}

func (p *pairing) collect(w http.ResponseWriter, id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	q := p.req
	if q == nil || q.id != id || (q.state != "waiting" && time.Since(q.done) > collectWithin) {
		writeJSON(w, map[string]string{"state": "gone"})
		return
	}
	out := map[string]string{"state": q.state}
	if q.state == "allowed" {
		key := randomHex(32)
		p.devices = slices.DeleteFunc(p.devices, device.expired)
		p.devices = append(p.devices, device{q.name, hashKey(key), time.Now(), q.renews})
		if err := p.save(); err != nil {
			log.Printf("could not save the paired phone (%v); it must pair again after a restart", err)
		}
		log.Printf("pairing: %s paired", q.name)
		out["key"] = key
		p.req = nil // a key is handed out once
	}
	writeJSON(w, out)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// phoneKind words the browser's description of itself. Nothing a device sends is
// shown on the PC as it is.
func phoneKind(ua string) string {
	for _, k := range []string{"iPhone", "iPad", "Android", "Macintosh", "Windows"} {
		if strings.Contains(ua, k) {
			switch k {
			case "Android":
				return "Android phone"
			case "Macintosh": // iPads say this too
				return "Mac or iPad"
			case "Windows":
				return "Windows PC"
			}
			return k
		}
	}
	return "unknown device"
}
