// Package payload is the box of files inside the setup program: a list with
// each file's size and SHA-256, then the packed files one after another.
package payload

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
)

type entry struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Packed int64  `json:"packed"`
	SHA256 string `json:"sha256"`
}

type File struct {
	Name string
	Data []byte
}

// Pack makes the box. FFmpeg takes over a minute and rarely changes, so big files
// are also kept packed in cache, by their SHA-256. "" keeps nothing.
func Pack(files []File, cache string) ([]byte, error) {
	list, bodies, errs := make([]entry, len(files)), make([][]byte, len(files)), make([]error, len(files))
	var wg sync.WaitGroup
	for i, f := range files {
		wg.Go(func() {
			sum := sha256.Sum256(f.Data)
			hash := hex.EncodeToString(sum[:])
			bodies[i], errs[i] = compressCached(f.Data, hash, cache)
			list[i] = entry{f.Name, int64(len(f.Data)), int64(len(bodies[i])), hash}
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			return nil, fmt.Errorf("%s: %w", files[i].Name, err)
		}
	}
	head, err := json.Marshal(list)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(head)
	out := binary.LittleEndian.AppendUint32(nil, uint32(len(head)))
	return slices.Concat(out, sum[:], head, bytes.Join(bodies, nil)), nil
}

func compressCached(b []byte, hash, cache string) ([]byte, error) {
	if cache == "" || len(b) < 20<<20 {
		return compress(b)
	}
	path := filepath.Join(cache, hash+".packed")
	if packed, err := os.ReadFile(path); err == nil {
		if back, err := decompress(packed, int64(len(b))); err == nil && bytes.Equal(back, b) {
			return packed, nil
		}
	}
	packed, err := compress(b)
	if err == nil {
		err = os.WriteFile(path, packed, 0o644)
	}
	return packed, err
}

// Unpack hands the files to each, one at a time, so only one is in memory.
func Unpack(b []byte, each func(File) error) error {
	list, body, err := read(b)
	if err != nil {
		return err
	}
	for _, e := range list {
		if e.Packed <= 0 || e.Packed > int64(len(body)) {
			return errDamaged
		}
		data, err := decompress(body[:e.Packed], e.Size)
		if err != nil {
			return fmt.Errorf("%s: %w", e.Name, err)
		}
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != e.SHA256 {
			return errDamaged
		}
		if err := each(File{e.Name, data}); err != nil {
			return err
		}
		body = body[e.Packed:]
	}
	return nil
}

// Size is how much room the files take once unpacked.
func Size(b []byte) (n int64) {
	list, _, _ := read(b)
	for _, e := range list {
		n += e.Size
	}
	return n
}

var errDamaged = errors.New("the setup file is damaged; download it again")

func read(b []byte) ([]entry, []byte, error) {
	const start = 4 + sha256.Size // the list's length and SHA-256
	if len(b) < start {
		return nil, nil, errDamaged
	}
	n := int64(binary.LittleEndian.Uint32(b))
	if n > int64(len(b)-start) {
		return nil, nil, errDamaged
	}
	head, body := b[start:start+n], b[start+n:]
	if sha256.Sum256(head) != [sha256.Size]byte(b[4:start]) {
		return nil, nil, errDamaged
	}
	var list []entry
	if json.Unmarshal(head, &list) != nil {
		return nil, nil, errDamaged
	}
	for _, e := range list { // plain names only: nothing may land outside the folder
		if e.Name == "" || e.Name != filepath.Base(e.Name) || e.Name == ".." || e.Name == "." {
			return nil, nil, errDamaged
		}
	}
	return list, body, nil
}
