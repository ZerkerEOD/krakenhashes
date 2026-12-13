package binary

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// memStore is an in-memory Store covering what the manager's add, extract and
// local-path code paths touch.
type memStore struct {
	versions map[int64]*BinaryVersion
	nextID   int64
}

func newMemStore() *memStore { return &memStore{versions: map[int64]*BinaryVersion{}, nextID: 1} }

func (s *memStore) CreateVersion(ctx context.Context, v *BinaryVersion) error {
	v.ID = s.nextID
	s.nextID++
	cp := *v
	s.versions[v.ID] = &cp
	return nil
}
func (s *memStore) GetVersion(ctx context.Context, id int64) (*BinaryVersion, error) {
	v, ok := s.versions[id]
	if !ok {
		return nil, fmt.Errorf("binary version not found: %d", id)
	}
	cp := *v
	return &cp, nil
}
func (s *memStore) UpdateVersion(ctx context.Context, v *BinaryVersion) error {
	cp := *v
	s.versions[v.ID] = &cp
	return nil
}
func (s *memStore) ListVersions(ctx context.Context, f map[string]interface{}) ([]*BinaryVersion, error) {
	return nil, nil
}
func (s *memStore) DeleteVersion(ctx context.Context, id int64) error { return nil }
func (s *memStore) GetLatestActive(ctx context.Context, t BinaryType) (*BinaryVersion, error) {
	return nil, nil
}
func (s *memStore) SetDefault(ctx context.Context, id int64) error { return nil }
func (s *memStore) GetDefault(ctx context.Context, t BinaryType) (*BinaryVersion, error) {
	return nil, nil
}
func (s *memStore) CountActiveBinaries(ctx context.Context, t BinaryType) (int, error) {
	return 0, nil
}
func (s *memStore) UpdateReferencesToDefault(ctx context.Context, oldID, newID int64) error {
	return nil
}
func (s *memStore) CreateAuditLog(ctx context.Context, l *BinaryAuditLog) error { return nil }

func newTestManager(t *testing.T) (*manager, *memStore) {
	t.Helper()
	st := newMemStore()
	m, err := NewManager(st, Config{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return m.(*manager), st
}

// TestManager_JohnIsNeverExtractedOrExecuted: a John archive uploads fine,
// is not extracted server-side, and the two server-executable entry points
// return the typed error instead of searching for a hashcat executable.
func TestManager_JohnIsNeverExtractedOrExecuted(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)

	ver := "1.9.0"
	v := &BinaryVersion{BinaryType: BinaryTypeJohn, CompressionType: CompressionType7z, FileName: "john-1.9.0.7z", Version: &ver}
	if err := m.AddVersionFromUpload(ctx, v, strings.NewReader("not really an archive"), 21); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if _, err := os.Stat(m.getLocalBinaryDir(v)); !os.IsNotExist(err) {
		t.Fatalf("john binary must not get a local extraction dir, stat err=%v", err)
	}

	if err := m.ExtractBinary(ctx, v.ID); !errors.Is(err, ErrNotServerExecutable) {
		t.Fatalf("ExtractBinary(john) = %v, want ErrNotServerExecutable", err)
	}
	if p, err := m.GetLocalBinaryPath(ctx, v.ID); !errors.Is(err, ErrNotServerExecutable) || p != "" {
		t.Fatalf("GetLocalBinaryPath(john) = (%q, %v), want ErrNotServerExecutable", p, err)
	}
}

// TestManager_HashcatLocalPathUnchanged: an already-extracted hashcat binary
// is found exactly as before.
func TestManager_HashcatLocalPathUnchanged(t *testing.T) {
	ctx := context.Background()
	m, st := newTestManager(t)

	ver := "7.1.2"
	v := &BinaryVersion{BinaryType: BinaryTypeHashcat, CompressionType: CompressionType7z, FileName: "hashcat-7.1.2.7z", Version: &ver}
	if err := st.CreateVersion(ctx, v); err != nil {
		t.Fatal(err)
	}
	localDir := m.getLocalBinaryDir(v)
	if err := os.MkdirAll(localDir, 0o750); err != nil {
		t.Fatal(err)
	}
	exe := "hashcat"
	if runtime.GOOS == "windows" {
		exe = "hashcat.exe"
	}
	want := filepath.Join(localDir, exe)
	if err := os.WriteFile(want, []byte("#!/bin/sh\n"), 0o750); err != nil {
		t.Fatal(err)
	}

	got, err := m.GetLocalBinaryPath(ctx, v.ID)
	if err != nil || got != want {
		t.Fatalf("GetLocalBinaryPath(hashcat) = (%q, %v), want %q", got, err, want)
	}
	if err := m.ExtractBinary(ctx, v.ID); err != nil {
		t.Fatalf("ExtractBinary(hashcat, already extracted) = %v, want nil", err)
	}
}
