package payload

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestPackAndUnpack(t *testing.T) {
	in := []File{{"a.exe", bytes.Repeat([]byte("Fingertip setup. "), 100_000)}, {"b.txt", []byte("short")}}
	b, err := Pack(in, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > len(in[0].Data)/50 {
		t.Errorf("%d bytes became %d", len(in[0].Data), len(b))
	}
	if n := Size(b); n != int64(len(in[0].Data)+5) {
		t.Errorf("size %d", n)
	}
	var out []File
	if err := Unpack(b, func(f File) error { out = append(out, f); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || out[1].Name != "b.txt" || !bytes.Equal(out[0].Data, in[0].Data) || !bytes.Equal(out[1].Data, in[1].Data) {
		t.Fatal("not the same back")
	}
	none := func(File) error { return nil }
	for _, cut := range []int{0, 3, 20, len(b) / 2, len(b) - 1} {
		if Unpack(b[:cut], none) == nil {
			t.Errorf("a file cut off at %d was accepted", cut)
		}
	}
	for i := 0; i < len(b); i += len(b)/40 + 1 { // a changed byte anywhere is noticed
		bad := bytes.Clone(b)
		bad[i] ^= 0x55
		if Unpack(bad, none) == nil {
			t.Errorf("byte %d changed and nobody noticed", i)
		}
	}
}

func TestNamesStayInTheFolder(t *testing.T) {
	for _, name := range []string{`..\evil.exe`, `C:\evil.exe`, "a/b", "..", ""} {
		b, err := Pack([]File{{name, []byte("x")}}, "")
		if err != nil {
			t.Fatal(err)
		}
		if Unpack(b, func(File) error { return nil }) == nil {
			t.Errorf("%q was accepted", name)
		}
	}
}

func TestCache(t *testing.T) {
	dir := t.TempDir()
	in := []File{{"big", bytes.Repeat([]byte("0123456789abcdef"), 2<<20)}}
	first, err := Pack(in, dir)
	if err != nil {
		t.Fatal(err)
	}
	kept, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(kept) != 1 {
		t.Fatalf("%q", kept)
	}
	os.WriteFile(kept[0], []byte("damaged"), 0o644) // must not end up in the box
	second, err := Pack(in, dir)
	if err != nil || !bytes.Equal(first, second) {
		t.Errorf("a damaged cache changed the box (%v)", err)
	}
}
