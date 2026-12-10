package main

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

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
