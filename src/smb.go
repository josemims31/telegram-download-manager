package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"

	"github.com/hirochachacha/go-smb2/v2"
	"github.com/hirochachacha/go-smb2/v2/auth"
	"github.com/hirochachacha/go-smb2/v2/x/wire"
)

type smbVolume struct {
	session *smb2.Session
	share   *smb2.Share
	base    string
}

func openSMBVolume(ctx context.Context, cfg Destination) (*smbVolume, error) {
	host, treeName, dir, err := splitSMB(cfg.Path)
	if err != nil {
		return nil, err
	}
	credentials := auth.NTLMCredential{User: cfg.Username, Password: cfg.Password}
	if domain, user, ok := strings.Cut(cfg.Username, "\\"); ok {
		credentials.Domain, credentials.User = &domain, user
	}
	dial := smb2.Dialer{Credentials: credentials, RequireMessageSigning: true}
	op, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	session, err := dial.Dial(op, host)
	if err != nil {
		return nil, fmt.Errorf("SMB 连接失败：%w", err)
	}
	tree, err := session.Mount(op, treeName)
	if err != nil {
		session.Close()
		return nil, fmt.Errorf("SMB 共享不可用：%w", err)
	}
	s := &smbVolume{session: session, share: tree}
	// Keep the configured directory chain open until the volume closes.
	if _, err := s.pinDirectories(op, dir); err != nil {
		s.Close()
		return nil, err
	}
	s.base = dir
	return s, nil
}

func (s *smbVolume) Close() error { return s.session.Close() }

func (s *smbVolume) openEntry(ctx context.Context, name string, access uint32, directory bool) (wire.FileId, Entry, error) {
	options := uint32(wire.FILE_OPEN_REPARSE_POINT | wire.FILE_NON_DIRECTORY_FILE)
	if directory {
		options = wire.FILE_OPEN_REPARSE_POINT | wire.FILE_DIRECTORY_FILE
	}
	request := s.share.Request().Create(strings.ReplaceAll(name, "/", "\\"), access, wire.FILE_OPEN, options, wire.FILE_ATTRIBUTE_NORMAL)
	if directory {
		// Other SMB opens cannot write or rename directories while their handles are held.
		request.Get(0).(*wire.CreateRequest).ShareAccess = wire.FILE_SHARE_READ
	}
	response, err := request.Do(ctx)
	if err != nil {
		return wire.FileId{}, Entry{}, err
	}
	defer response.Close()
	info, err := response.Create(0)
	if err != nil {
		return wire.FileId{}, Entry{}, err
	}
	id := info.FileId().Decode()
	attributes := info.FileAttributes()
	if attributes&wire.FILE_ATTRIBUTE_REPARSE_POINT != 0 || (attributes&wire.FILE_ATTRIBUTE_DIRECTORY != 0) != directory {
		s.releaseDirectories(ctx, []wire.FileId{id})
		return wire.FileId{}, Entry{}, os.ErrPermission
	}
	return id, Entry{path.Base(name), directory, info.EndofFile(), info.LastWriteTime().Time()}, nil
}

func (s *smbVolume) closeHandle(ctx context.Context, id wire.FileId) error {
	response, err := s.share.Request().WithFileID(id).Close().Do(ctx)
	if err == nil {
		response.Close()
	}
	return err
}

func (s *smbVolume) releaseDirectories(ctx context.Context, ids []wire.FileId) {
	if len(ids) == 0 {
		return
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	for i := len(ids) - 1; i >= 0; i-- {
		_ = s.closeHandle(cleanup, ids[i])
	}
}

func (s *smbVolume) pinDirectories(ctx context.Context, dir string) ([]wire.FileId, error) {
	if dir == "" {
		return nil, nil
	}
	if !safeRelative(dir) {
		return nil, os.ErrPermission
	}
	current := s.base
	var ids []wire.FileId
	for part := range strings.SplitSeq(dir, "/") {
		current = path.Join(current, part)
		id, _, err := s.openEntry(ctx, current, wire.FILE_TRAVERSE|wire.FILE_READ_ATTRIBUTES, true)
		if err != nil {
			s.releaseDirectories(ctx, ids)
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func (s *smbVolume) list(ctx context.Context, dir string) ([]Entry, error) {
	op, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ids, err := s.pinDirectories(op, dir)
	if err != nil {
		return nil, err
	}
	defer s.releaseDirectories(op, ids)
	files, err := s.share.ReadDir(op, path.Join(s.base, dir))
	return mapEntries(files), err
}

func (s *smbVolume) open(ctx context.Context, name string) (io.ReadCloser, Entry, error) {
	if !safeRelative(name) {
		return nil, Entry{}, os.ErrPermission
	}
	op, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	dir, _ := path.Split(name)
	ids, err := s.pinDirectories(op, strings.TrimSuffix(dir, "/"))
	if err != nil {
		return nil, Entry{}, err
	}
	defer s.releaseDirectories(op, ids)
	id, info, err := s.openEntry(op, path.Join(s.base, name), wire.GENERIC_READ, false)
	if err != nil {
		return nil, Entry{}, err
	}
	return &smbReader{volume: s, ctx: ctx, id: id, size: info.Size}, info, nil
}

func (s *smbVolume) changeFile(ctx context.Context, name string, infoClass uint8, info wire.Encoder) error {
	op, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	dir, _ := path.Split(name)
	ids, err := s.pinDirectories(op, strings.TrimSuffix(dir, "/"))
	if err != nil {
		return err
	}
	defer s.releaseDirectories(op, ids)
	id, _, err := s.openEntry(op, path.Join(s.base, name), wire.DELETE, false)
	if err != nil {
		return err
	}
	response, err := s.share.Request().WithFileID(id).SetInfo(wire.SMB2_0_INFO_FILE, infoClass, 0, info).Do(op)
	if err == nil {
		response.Close()
	}
	closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer closeCancel()
	return errors.Join(err, s.closeHandle(closeCtx, id))
}

func (s *smbVolume) remove(ctx context.Context, name string) error {
	if !safeRelative(name) && !tempName.MatchString(name) {
		return os.ErrPermission
	}
	return s.changeFile(ctx, name, wire.FileDispositionInformation, &wire.FileDispositionInformationEncoder{DeletePending: 1})
}

func (s *smbVolume) create(ctx context.Context, name string) (fileWriter, error) {
	if !tempName.MatchString(name) {
		return nil, os.ErrPermission
	}
	op, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// Exclusive creation uses FILE_OPEN_REPARSE_POINT for the final component.
	f, err := s.share.OpenFile(op, path.Join(s.base, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	return &smbFile{f, ctx}, nil
}

func (s *smbVolume) exists(ctx context.Context, name string) (bool, error) {
	if !validLeaf(name) {
		return false, os.ErrPermission
	}
	op, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, err := s.share.Lstat(op, path.Join(s.base, name))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (s *smbVolume) publish(ctx context.Context, from, to string) error {
	if !tempName.MatchString(from) || !validLeaf(to) {
		return os.ErrPermission
	}
	dst := strings.ReplaceAll(path.Join(s.base, to), "/", "\\")
	return s.changeFile(ctx, from, wire.FileRenameInformation, &wire.FileRenameInformationType2Encoder{FileName: dst})
}

type smbReader struct {
	volume *smbVolume
	ctx    context.Context
	id     wire.FileId
	size   int64
	offset int64
}

func (f *smbReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if f.offset >= f.size {
		return 0, io.EOF
	}
	op, cancel := context.WithTimeout(f.ctx, 30*time.Second)
	defer cancel()
	length := min(int64(len(p)), f.size-f.offset, 64<<10)
	response, err := f.volume.share.Request().WithFileID(f.id).Read(uint32(length), uint64(f.offset)).Do(op)
	if err != nil {
		return 0, err
	}
	defer response.Close()
	read, err := response.Read(0)
	if err != nil {
		return 0, err
	}
	data := read.Data()
	if len(data) == 0 || int64(len(data)) > length {
		return 0, io.ErrUnexpectedEOF
	}
	n := copy(p, data)
	f.offset += int64(n)
	return n, nil
}

func (f *smbReader) Close() error {
	op, cancel := context.WithTimeout(context.WithoutCancel(f.ctx), 15*time.Second)
	defer cancel()
	return f.volume.closeHandle(op, f.id)
}

type smbFile struct {
	file *smb2.File
	ctx  context.Context
}

func (f *smbFile) Write(p []byte) (int, error) {
	op, cancel := context.WithTimeout(f.ctx, 30*time.Second)
	defer cancel()
	return f.file.Write(op, p)
}

func (f *smbFile) Sync() error {
	op, cancel := context.WithTimeout(f.ctx, 25*time.Second)
	defer cancel()
	return f.file.Sync(op)
}

func (f *smbFile) Close() error {
	op, cancel := context.WithTimeout(context.WithoutCancel(f.ctx), 15*time.Second)
	defer cancel()
	return f.file.Close(op)
}
