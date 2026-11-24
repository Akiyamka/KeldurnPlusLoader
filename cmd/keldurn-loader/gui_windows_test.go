package main

import (
	"testing"
	"unsafe"
)

// Win32 structure sizes on x64, as the API expects them.
func TestStructSizes(t *testing.T) {
	if s := unsafe.Sizeof(wndClassEx{}); s != 80 {
		t.Errorf("WNDCLASSEXW %d, want 80", s)
	}
	if s := unsafe.Sizeof(msg{}); s != 48 {
		t.Errorf("MSG %d, want 48", s)
	}
	if s := unsafe.Sizeof(browseInfo{}); s != 64 {
		t.Errorf("BROWSEINFOW %d, want 64", s)
	}
}
