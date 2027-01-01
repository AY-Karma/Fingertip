//go:build !box

package main

// Without the files inside, this program is the uninstaller. package.ps1 builds
// both from the same code.
var box []byte
