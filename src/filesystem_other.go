//go:build !linux

package main

import (
	"os"
	"path/filepath"
	"strings"
)

func linkStaged(localVolume, string, localVolume, string) error {
	return errStageCopy
}

func networkVolume(*os.Root) bool { return false }

func directoryAccess(string) accessInfo { return accessInfo{} }

func serviceWritePaths() ([]string, error) { return nil, nil }

// Open an already resolved path without allowing a replaced path component
// to redirect the destination. Keep each parent anchored while opening its child.
func openLocalRoot(name string) (*os.Root, error) {
	if !filepath.IsAbs(name) {
		return nil, os.ErrInvalid
	}
	base := filepath.VolumeName(name) + string(filepath.Separator)
	rel, err := filepath.Rel(base, name)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, os.ErrInvalid
	}
	root, err := os.OpenRoot(base)
	if err != nil || rel == "." {
		return root, err
	}
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		before, err := root.Lstat(part)
		if err != nil || !before.IsDir() {
			root.Close()
			if err != nil {
				return nil, err
			}
			return nil, os.ErrPermission
		}
		next, err := root.OpenRoot(part)
		root.Close()
		if err != nil {
			return nil, err
		}
		after, err := next.Stat(".")
		if err != nil || !os.SameFile(before, after) {
			next.Close()
			return nil, os.ErrPermission
		}
		root = next
	}
	return root, nil
}
