// pack is used by package.ps1 to make the files people download:
//
//	pack box <out> <cache> <file>...      puts files in the box that setup carries
//	pack brand <exe> <name> <version>     adds the icon, the name that Windows shows, and a manifest
//
// Windows does the second part itself (UpdateResource), so no resource compiler
// is needed. It must run before a program is signed.
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"

	"fingertip/internal/payload"

	"golang.org/x/sys/windows"
)

func main() {
	var err error
	switch a := os.Args[1:]; {
	case len(a) >= 4 && a[0] == "box":
		err = box(a[1], a[2], a[3:])
	case len(a) == 4 && a[0] == "brand":
		for range 5 { // a virus scanner may hold the new file for a moment
			if err = brand(a[1], a[2], a[3]); err == nil {
				break
			}
			time.Sleep(time.Second)
		}
	default:
		err = fmt.Errorf("use: pack box <out> <cache> <file>...   or   pack brand <exe> <name> <version>")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func box(out, cache string, paths []string) error {
	var files []payload.File
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files = append(files, payload.File{Name: filepath.Base(p), Data: b})
	}
	b, err := payload.Pack(files, cache)
	if err != nil {
		return err
	}
	return os.WriteFile(out, b, 0o644)
}

const manifest = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <trustInfo xmlns="urn:schemas-microsoft-com:asm.v3"><security><requestedPrivileges>
    <requestedExecutionLevel level="asInvoker" uiAccess="false"/>
  </requestedPrivileges></security></trustInfo>
  <compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1"><application>
    <supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>
  </application></compatibility>
  <dependency><dependentAssembly>
    <assemblyIdentity type="win32" name="Microsoft.Windows.Common-Controls" version="6.0.0.0" processorArchitecture="*" publicKeyToken="6595b64144ccf1df" language="*"/>
  </dependentAssembly></dependency>
</assembly>`

var (
	kernel32   = windows.NewLazySystemDLL("kernel32.dll")
	procBegin  = kernel32.NewProc("BeginUpdateResourceW")
	procUpdate = kernel32.NewProc("UpdateResourceW")
	procEnd    = kernel32.NewProc("EndUpdateResourceW")
)

func brand(exe, name, version string) error {
	icon, err := os.ReadFile(filepath.Join("web", "icon-512.png")) // package.ps1 runs this in agent\
	if err != nil {
		return err
	}
	big, err := png.Decode(bytes.NewReader(icon))
	if err != nil {
		return err
	}
	path, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return err
	}
	h, _, err := procBegin.Call(uintptr(unsafe.Pointer(path)), 0)
	if h == 0 {
		return fmt.Errorf("%s: %w", exe, err)
	}
	const typeIcon, typeGroup, typeVersion, typeManifest, english = 3, 14, 16, 24, 0x409
	add := func(typ, id uintptr, b []byte) {
		if r, _, e := procUpdate.Call(h, typ, id, english, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b))); r == 0 && err == nil {
			err = e
		}
	}
	err = nil
	sizes := []int{16, 24, 32, 48, 256}
	group := []byte{0, 0, 1, 0, byte(len(sizes)), 0} // GRPICONDIR
	for i, side := range sizes {
		b := shrink(big, side)
		add(typeIcon, uintptr(i+1), b)
		group = append(group, byte(side), byte(side), 0, 0, 1, 0, 32, 0) // 256 is written as 0
		group = binary.LittleEndian.AppendUint32(group, uint32(len(b)))
		group = binary.LittleEndian.AppendUint16(group, uint16(i+1))
	}
	add(typeGroup, 1, group)
	add(typeManifest, 1, []byte(manifest))
	add(typeVersion, 1, versionInfo(name, version, filepath.Base(exe)))
	discard := uintptr(0)
	if err != nil {
		discard = 1
	}
	if r, _, e := procEnd.Call(h, discard); r == 0 && err == nil {
		err = e
	}
	if err != nil {
		return fmt.Errorf("%s: %w", exe, err)
	}
	return nil
}

// shrink averages the pixels, which keeps the small icons clean.
func shrink(src image.Image, side int) []byte {
	out := image.NewNRGBA(image.Rect(0, 0, side, side))
	b := src.Bounds()
	for y := range side {
		for x := range side {
			var r, g, bl, a, n uint64
			for sy := b.Min.Y + y*b.Dy()/side; sy < b.Min.Y+(y+1)*b.Dy()/side; sy++ {
				for sx := b.Min.X + x*b.Dx()/side; sx < b.Min.X+(x+1)*b.Dx()/side; sx++ {
					cr, cg, cb, ca := src.At(sx, sy).RGBA()
					r, g, bl, a, n = r+uint64(cr), g+uint64(cg), bl+uint64(cb), a+uint64(ca), n+1
				}
			}
			out.Set(x, y, color.RGBA64{uint16(r / n), uint16(g / n), uint16(bl / n), uint16(a / n)})
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, out)
	return buf.Bytes()
}

// versionInfo makes a VS_VERSIONINFO block: nested pieces, each with its length,
// the length of its value, its kind and its name, all on 4-byte borders.
func versionInfo(name, version, file string) []byte {
	le := binary.LittleEndian
	pad := func(b []byte) []byte {
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
		return b
	}
	wide := func(s string) (b []byte) {
		for _, c := range append(utf16.Encode([]rune(s)), 0) {
			b = le.AppendUint16(b, c)
		}
		return b
	}
	block := func(key string, isText uint16, valueLen int, value []byte, children ...[]byte) []byte {
		b := []byte{0, 0}
		b = le.AppendUint16(b, uint16(valueLen))
		b = le.AppendUint16(b, isText)
		b = pad(append(b, wide(key)...))
		b = append(b, value...)
		for _, c := range children {
			b = append(pad(b), c...)
		}
		le.PutUint16(b, uint16(len(b)))
		return b
	}
	str := func(k, v string) []byte { return block(k, 1, len(utf16.Encode([]rune(v)))+1, wide(v)) }
	var n [4]uint32
	for i, part := range strings.SplitN(version, ".", 4) {
		v, _ := strconv.Atoi(part)
		n[i] = uint32(v) & 0xffff
	}
	ms, ls := n[0]<<16|n[1], n[2]<<16|n[3]
	var fixed []byte
	for _, v := range []uint32{0xFEEF04BD, 0x10000, ms, ls, ms, ls, 0x3F, 0, 0x40004, 1, 0, 0, 0} {
		fixed = le.AppendUint32(fixed, v)
	}
	return block("VS_VERSION_INFO", 0, len(fixed), fixed,
		block("StringFileInfo", 1, 0, nil, block("040904B0", 1, 0, nil,
			str("FileDescription", name), str("ProductName", "Fingertip"), str("FileVersion", version), str("ProductVersion", version), str("OriginalFilename", file))),
		block("VarFileInfo", 1, 0, nil, block("Translation", 0, 4, []byte{9, 4, 0xB0, 4})))
}
