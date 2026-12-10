package main

import (
	"bytes"
	"io"
	"os"
	"testing"
)

func TestSMBGuardedNestedDirectory(t *testing.T) {
	share := os.Getenv("TDM_TEST_SMB_NESTED")
	if share == "" {
		t.Skip("requires an isolated nested SMB directory")
	}
	dst := Destination{Type: "smb", Path: share, Username: "tgdl-fixture", Password: "test-only"}
	v, err := openSMBVolume(t.Context(), dst)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if _, err := v.list(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	temp := ".tdm-" + newID() + ".part"
	data := bytes.Repeat([]byte("SMB fixture line\n"), 8192)
	w, err := v.create(t.Context(), temp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Write(data); err != nil {
		w.Close()
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	name := newID() + ".txt"
	if err := v.publish(t.Context(), temp, name); err != nil {
		t.Fatal(err)
	}
	reader, info, err := v.open(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(reader)
	if closeErr := reader.Close(); err != nil || closeErr != nil || !bytes.Equal(got, data) || info.Size != int64(len(data)) {
		t.Fatalf("unexpected SMB content or close error: %d bytes, metadata size %d, read %v, close %v", len(got), info.Size, err, closeErr)
	}
	if err := v.remove(t.Context(), name); err != nil {
		t.Fatal(err)
	}
	if exists, err := v.exists(t.Context(), name); err != nil || exists {
		t.Fatalf("removed SMB entry still present: %v (%v)", exists, err)
	}
}

func TestSMBDirectoryPinPreventsRename(t *testing.T) {
	share := os.Getenv("TDM_TEST_SMB_DIRECTORY_GUARD")
	if share == "" {
		t.Skip("requires a share that enforces SMB sharing permissions")
	}
	dst := Destination{Type: "smb", Path: share, Username: "tgdl-fixture", Password: "test-only"}
	other, err := openSMBVolume(t.Context(), dst)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	dst.Path += "/guarded"
	pinned, err := openSMBVolume(t.Context(), dst)
	if err != nil {
		t.Fatal(err)
	}
	renameErr := other.share.Rename(t.Context(), "guarded", "renamed")
	if err := pinned.Close(); err != nil {
		t.Fatal(err)
	}
	if renameErr == nil {
		_ = other.share.Rename(t.Context(), "renamed", "guarded")
		t.Fatal("the directory could be renamed while its handle was held")
	}
	if err := other.share.Rename(t.Context(), "guarded", "renamed"); err != nil {
		t.Fatalf("rename after closing the directory handle: %v", err)
	}
	if err := other.share.Rename(t.Context(), "renamed", "guarded"); err != nil {
		t.Fatal(err)
	}
}
