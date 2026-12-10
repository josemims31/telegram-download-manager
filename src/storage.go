package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hirochachacha/go-smb2/v2"
	"github.com/hirochachacha/go-smb2/v2/x/wire"
)

type Entry struct {
	Name      string
	Directory bool
	Size      int64
	Modified  time.Time
}

type fileWriter interface {
	io.WriteCloser
	Sync() error
}

type volume interface {
	io.Closer
	list(context.Context, string) ([]Entry, error)
	open(context.Context, string) (io.ReadCloser, Entry, error)
	remove(context.Context, string) error
	create(context.Context, string) (fileWriter, error)
	exists(context.Context, string) (bool, error)
	publish(context.Context, string, string) error
}

var (
	smbHost      = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{0,251}$`)
	tempName     = regexp.MustCompile(`^\.tdm-[a-f0-9]{32}\.part$`)
	errCollision = os.ErrExist
)

func validLeaf(name string) bool {
	return name != "" && name != "." && name != ".." && utf8.ValidString(name) &&
		!strings.ContainsAny(name, "/\\\x00:*?\"<>|") && !strings.HasSuffix(name, ".") &&
		!strings.HasSuffix(name, " ") && !strings.HasPrefix(strings.ToLower(name), ".tdm-") &&
		!strings.HasPrefix(strings.ToLower(name), ".tgdl-") && len(name) <= 255 &&
		!strings.ContainsFunc(name, unicode.IsControl) && filepath.IsLocal(name)
}

func safeRelative(name string) bool {
	if len(name) > 4096 {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if !validLeaf(part) {
			return false
		}
	}
	return true
}

func assetName(name string, post int) string {
	name = strings.Trim(name, " .")
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune("/\\:*?\"<>|", r) {
			return '_'
		}
		return r
	}, name)
	if len(name) > 200 {
		ext := path.Ext(name)
		if len(ext) > 20 {
			ext = ""
		}
		n := 200 - len(ext)
		for !utf8.RuneStart(name[n]) {
			n--
		}
		name = strings.TrimRight(name[:n], " .") + ext
	}
	if !validLeaf(name) {
		return fmt.Sprintf("telegram-%d", post)
	}
	return name
}

func splitSMB(raw string) (host, share, dir string, err error) {
	raw = strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if strings.HasPrefix(strings.ToLower(raw), "smb://") {
		raw = raw[4:]
	}
	if !strings.HasPrefix(raw, "//") {
		return "", "", "", os.ErrInvalid
	}
	fields := strings.Split(strings.TrimSuffix(raw[2:], "/"), "/")
	if len(fields) < 2 || !smbHost.MatchString(fields[0]) {
		return "", "", "", os.ErrInvalid
	}
	for _, s := range fields[1:] {
		if !validLeaf(s) {
			return "", "", "", os.ErrInvalid
		}
	}
	return fields[0], fields[1], strings.Join(fields[2:], "/"), nil
}

func openVolume(ctx context.Context, cfg Destination) (volume, error) {
	switch cfg.Type {
	case "local":
		name := cfg.localPath
		if name == "" {
			name = cfg.Path
		}
		root, err := openLocalRoot(name)
		if err != nil {
			return nil, err
		}
		if cfg.RequireNetworkMount && !networkVolume(root) {
			root.Close()
			return nil, errNetworkMount
		}
		return localVolume{root}, nil
	case "smb":
		return openSMBVolume(ctx, cfg)
	case "webdav":
		return makeDAV(cfg)
	default:
		return nil, os.ErrInvalid
	}
}

func fileEntry(info os.FileInfo) Entry {
	return Entry{info.Name(), info.IsDir(), info.Size(), info.ModTime()}
}

type localVolume struct{ root *os.Root }

func (l localVolume) Close() error { return l.root.Close() }

func (l localVolume) dir(dir string) (*os.Root, error) {
	prefix := ""
	for _, part := range strings.Split(dir, "/") {
		if part == "" && dir == "" {
			break
		}
		if !validLeaf(part) {
			return nil, os.ErrPermission
		}
		prefix = path.Join(prefix, part)
		info, err := l.root.Lstat(prefix)
		if err != nil {
			return nil, err
		}
		if !plain(info) || !info.IsDir() {
			return nil, os.ErrPermission
		}
	}
	return l.root.OpenRoot(path.Join(".", dir))
}

func (l localVolume) list(_ context.Context, dir string) ([]Entry, error) {
	parent, err := l.dir(dir)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	f, err := parent.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	files, err := f.Readdir(-1)
	return mapEntries(files), err
}

func (l localVolume) open(_ context.Context, name string) (io.ReadCloser, Entry, error) {
	dir, leaf := path.Split(name)
	parent, err := l.dir(strings.TrimSuffix(dir, "/"))
	if err != nil {
		return nil, Entry{}, err
	}
	defer parent.Close()
	before, err := parent.Lstat(leaf)
	if err != nil {
		return nil, Entry{}, err
	}
	if !plain(before) || !before.Mode().IsRegular() {
		return nil, Entry{}, os.ErrPermission
	}
	f, err := parent.Open(leaf)
	if err != nil {
		return nil, Entry{}, err
	}
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) {
		f.Close()
		return nil, Entry{}, os.ErrPermission
	}
	return f, fileEntry(after), nil
}

func (l localVolume) remove(_ context.Context, name string) error {
	dir, leaf := path.Split(name)
	parent, err := l.dir(strings.TrimSuffix(dir, "/"))
	if err != nil {
		return err
	}
	defer parent.Close()
	info, err := parent.Lstat(leaf)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return os.ErrPermission
	}
	return parent.Remove(leaf)
}

func (l localVolume) create(_ context.Context, name string) (fileWriter, error) {
	return l.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
}
func (l localVolume) exists(_ context.Context, name string) (bool, error) {
	_, err := l.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
func (l localVolume) publish(_ context.Context, from, to string) error {
	return l.root.Link(from, to)
}

func plain(info os.FileInfo) bool {
	if stat, ok := info.(*smb2.FileStat); ok && stat.FileAttributes&wire.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return false
	}
	return info.Mode().IsRegular() || info.Mode().Type() == os.ModeDir
}

func mapEntries(files []os.FileInfo) []Entry {
	entries := make([]Entry, 0, len(files))
	for _, f := range files {
		if validLeaf(f.Name()) && plain(f) {
			entries = append(entries, fileEntry(f))
		}
	}
	return entries
}

func atomicFile(name string, data []byte, perm os.FileMode) error {
	file, err := os.CreateTemp(filepath.Dir(name), ".write-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err = file.Chmod(perm); err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	err = errors.Join(err, file.Close())
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), name)
}
