package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Query the running unit, including drop-ins, without a shell or user arguments.
func serviceWritePaths() ([]string, error) {
	if os.Getenv("INVOCATION_ID") == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, "/usr/bin/busctl", "--json=short", "get-property",
		"org.freedesktop.systemd1", "/org/freedesktop/systemd1/unit/self",
		"org.freedesktop.systemd1.Service", "ProtectSystem", "ReadWritePaths").Output()
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	var protection struct{ Data string }
	if err := dec.Decode(&protection); err != nil {
		return nil, err
	}
	if protection.Data != "strict" {
		return nil, nil
	}
	var paths struct{ Data []string }
	if err := dec.Decode(&paths); err != nil {
		return nil, err
	}
	return append([]string{}, paths.Data...), nil
}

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
	return isNetworkFS(uint32(info.Type))
}

func isNetworkFS(kind uint32) bool {
	const cifsMagic = 0xff534d42
	const smb2Magic = 0xfe534d42
	switch kind {
	case unix.NFS_SUPER_MAGIC, cifsMagic, smb2Magic:
		return true
	default:
		return false
	}
}

func directoryAccess(path string) accessInfo {
	var fs unix.Statfs_t
	if unix.Statfs(path, &fs) != nil {
		return accessInfo{}
	}
	var stat unix.Stat_t
	if unix.Lstat(path, &stat) != nil || stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		return accessInfo{}
	}
	info := accessInfo{known: true, nfs: fs.Type == unix.NFS_SUPER_MAGIC,
		network: isNetworkFS(uint32(fs.Type)), owner: int(stat.Uid) == os.Geteuid(),
		readOnly: fs.Flags&unix.ST_RDONLY != 0}
	if info.readOnly && os.Getenv("INVOCATION_ID") != "" {
		// PID 1 sees host mounts. Its mountinfo may be restricted, so also
		// check the underlying filesystem and recheck from the root shell.
		host, err := os.ReadFile("/proc/1/mountinfo")
		if err == nil {
			info.sandbox = writableMount(path, string(host), true)
		} else if mounts, err := os.ReadFile("/proc/self/mountinfo"); err == nil {
			info.sandbox = writableMount(path, string(mounts), false)
		}
	}
	return info
}
