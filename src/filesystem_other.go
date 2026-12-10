//go:build !linux

package main

import "os"

func linkStaged(localVolume, string, localVolume, string) error {
	return errStageCopy
}

func networkVolume(*os.Root) bool { return false }
