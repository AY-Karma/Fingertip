package payload

// Files are packed with the compressor built into Windows 8 and later
// (cabinet.dll). It gets FFmpeg about a third smaller than zip does, and the
// setup program needs no unpacking code of its own.

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	cabinet              = windows.NewLazySystemDLL("cabinet.dll")
	procCreateCompressor = cabinet.NewProc("CreateCompressor")
	procCompress         = cabinet.NewProc("Compress")
	procCloseCompressor  = cabinet.NewProc("CloseCompressor")
	procSetInformation   = cabinet.NewProc("SetCompressorInformation")
	procCreateDecomp     = cabinet.NewProc("CreateDecompressor")
	procDecompress       = cabinet.NewProc("Decompress")
	procCloseDecomp      = cabinet.NewProc("CloseDecompressor")
)

const (
	algorithm  = 5 // COMPRESS_ALGORITHM_LZMS, the smallest
	blockSize  = 1 // COMPRESS_INFORMATION_CLASS_BLOCK_SIZE
	block      = 64 << 20
	maxContent = 1 << 30
)

func compress(b []byte) ([]byte, error) {
	if len(b) == 0 {
		return nil, errors.New("nothing to compress")
	}
	var h uintptr
	if r, _, err := procCreateCompressor.Call(algorithm, 0, uintptr(unsafe.Pointer(&h))); r == 0 {
		return nil, fmt.Errorf("CreateCompressor: %w", err)
	}
	defer procCloseCompressor.Call(h)
	size := uint32(block)
	if r, _, err := procSetInformation.Call(h, blockSize, uintptr(unsafe.Pointer(&size)), 4); r == 0 {
		return nil, fmt.Errorf("SetCompressorInformation: %w", err)
	}
	out := make([]byte, len(b)+len(b)/8+1<<20)
	var n uintptr
	if r, _, err := procCompress.Call(h, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)),
		uintptr(unsafe.Pointer(&out[0])), uintptr(len(out)), uintptr(unsafe.Pointer(&n))); r == 0 {
		return nil, fmt.Errorf("Compress: %w", err)
	}
	return out[:n], nil
}

// decompress unpacks b, which must hold exactly size bytes.
func decompress(b []byte, size int64) ([]byte, error) {
	if len(b) == 0 || size <= 0 || size > maxContent {
		return nil, errors.New("damaged")
	}
	var h uintptr
	if r, _, err := procCreateDecomp.Call(algorithm, 0, uintptr(unsafe.Pointer(&h))); r == 0 {
		return nil, fmt.Errorf("CreateDecompressor: %w", err)
	}
	defer procCloseDecomp.Call(h)
	out := make([]byte, size)
	var n uintptr
	if r, _, err := procDecompress.Call(h, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)),
		uintptr(unsafe.Pointer(&out[0])), uintptr(len(out)), uintptr(unsafe.Pointer(&n))); r == 0 {
		return nil, fmt.Errorf("Decompress: %w", err)
	}
	if int64(n) != size {
		return nil, errors.New("damaged")
	}
	return out, nil
}
