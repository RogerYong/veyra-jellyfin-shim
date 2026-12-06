package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

type instanceLock struct {
	handle windows.Handle
	name   string
}

// acquireSingleInstance creates a per-config-path Windows named mutex so the same
// config cannot be launched twice, while allowing distinct configs (e.g. Jellyfin + Emby)
// to run side by side.
func acquireSingleInstance(cfgPath string) (*instanceLock, bool, error) {
	norm := strings.ToLower(filepath.Clean(cfgPath))
	sum := sha256.Sum256([]byte(norm))
	name := "Local\\VeyraJellyfinShim-" + hex.EncodeToString(sum[:8])

	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, false, err
	}
	h, err := windows.CreateMutex(nil, false, namePtr)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &instanceLock{handle: h, name: name}, true, nil
}

func (l *instanceLock) Release() {
	if l == nil || l.handle == 0 {
		return
	}
	_ = windows.CloseHandle(l.handle)
	l.handle = 0
}
