package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Anchor the resolved destination without following a replaced path component.
// O_PATH leaves execute-only parent directories usable for traversal.
func openLocalRoot(name string) (*os.Root, error) {
	if !filepath.IsAbs(name) {
		return nil, os.ErrInvalid
	}
	const flags = unix.O_PATH | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Open("/", flags, 0)
	if err != nil {
		return nil, err
	}
	for part := range strings.SplitSeq(strings.TrimPrefix(filepath.Clean(name), "/"), "/") {
		if part == "" {
			break
		}
		next, err := unix.Openat(fd, part, flags, 0)
		unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
	}
	defer unix.Close(fd)
	return os.OpenRoot("/proc/self/fd/" + strconv.Itoa(fd))
}

func linkStaged(src localVolume, from string, dst localVolume, to string) error {
	source, err := src.root.Open(".")
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := dst.root.Open(".")
	if err != nil {
		return err
	}
	defer target.Close()
	err = unix.Linkat(int(source.Fd()), from, int(target.Fd()), to, 0)
	if errors.Is(err, unix.EXDEV) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EMLINK) {
		return errStageCopy
	}
	return err
}

func networkVolume(root *os.Root) bool {
	dir, err := root.Open(".")
	if err != nil {
		return false
	}
	defer dir.Close()
	var info unix.Statfs_t
	if err := unix.Fstatfs(int(dir.Fd()), &info); err != nil {
		return false
	}
	const cifsMagic = 0xff534d42
	const smb2Magic = 0xfe534d42
	switch uint32(info.Type) {
	case unix.NFS_SUPER_MAGIC, cifsMagic, smb2Magic:
		return true
	default:
		return false
	}
}
