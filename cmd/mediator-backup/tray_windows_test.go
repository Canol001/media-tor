package main

import (
	"testing"
	"unsafe"
)

func TestTrayParts(t *testing.T) {
	// Windows reads these structures by their size.
	if got := unsafe.Sizeof(notifyData{}); unsafe.Sizeof(uintptr(0)) == 8 && got != 976 {
		t.Errorf("the notification structure is %d bytes, Windows expects 976", got)
	}
	icon := loadIcon()
	if icon == 0 {
		t.Fatal("the icon could not be made")
	}
	destroyIcon.Call(icon)
	s := &system{}
	if id := s.DeviceID(); len(id) != 64 || id != s.DeviceID() {
		t.Errorf("device number %q", id)
	}
	sealed, err := s.Protect([]byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := s.Unprotect(sealed); err != nil || string(plain) != "secret" || string(sealed) == "secret" {
		t.Fatal("protecting failed", err)
	}
}
