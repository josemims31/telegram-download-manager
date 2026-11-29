//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows"
)

func lockState(name string) (*os.File, error) {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	var loc windows.Overlapped
	err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &loc)
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
