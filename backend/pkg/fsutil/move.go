package fsutil

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// MoveFileIntoPlace renames src onto dst, falling back to copy+delete when
// src and dst live on different filesystems (temp dirs and the data dir
// frequently do). The source file is always consumed: on success it has been
// renamed away, on failure it is removed.
//
// The cross-filesystem fallback stages the copy into a temporary file in the
// destination directory and only renames that fully-written file onto dst.
// A failed or interrupted copy therefore never truncates or destroys a file
// that already exists at dst.
func MoveFileIntoPlace(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}

	srcFile, err := os.Open(src)
	if err != nil {
		os.Remove(src)
		return fmt.Errorf("failed to open temp file: %w", err)
	}
	defer srcFile.Close()

	// Stage into a sibling temp file in the destination directory so an
	// interrupted copy cannot damage a resource already present at dst.
	staging, err := os.CreateTemp(filepath.Dir(dst), ".kh_move_*.part")
	if err != nil {
		os.Remove(src)
		return fmt.Errorf("failed to create staging file: %w", err)
	}
	stagingPath := staging.Name()

	if _, err := io.Copy(staging, srcFile); err != nil {
		staging.Close()
		os.Remove(stagingPath)
		os.Remove(src)
		return fmt.Errorf("failed to copy into staging file: %w", err)
	}
	if err := staging.Close(); err != nil {
		os.Remove(stagingPath)
		os.Remove(src)
		return fmt.Errorf("failed to finalize staging file: %w", err)
	}

	// The staging file is complete and on the same filesystem as dst, so this
	// rename is atomic and only replaces dst once the new content is durable.
	if err := os.Rename(stagingPath, dst); err != nil {
		os.Remove(stagingPath)
		os.Remove(src)
		return fmt.Errorf("failed to move file into place: %w", err)
	}

	os.Remove(src)
	return nil
}

// BackupForReplace copies an existing file to a sibling temp file so the
// original can be restored if an in-place replace must be rolled back (e.g. a
// database update fails after the new content is placed). It returns the
// backup path, or "" when the file does not exist (nothing to back up).
func BackupForReplace(path string) (string, error) {
	src, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	defer src.Close()

	bak, err := os.CreateTemp(filepath.Dir(path), ".kh_bak_*")
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(bak, src); err != nil {
		bak.Close()
		os.Remove(bak.Name())
		return "", err
	}
	if err := bak.Close(); err != nil {
		os.Remove(bak.Name())
		return "", err
	}
	return bak.Name(), nil
}

// RestoreBackup undoes an in-place replace by moving the backup produced by
// BackupForReplace back onto dst. When backup is "" (there was no prior file)
// it removes dst so the destination returns to not existing. The backup sits in
// dst's directory, so the rename stays on one filesystem.
func RestoreBackup(backup, dst string) error {
	if backup == "" {
		return os.Remove(dst)
	}
	return os.Rename(backup, dst)
}

// DiscardBackup removes a backup produced by BackupForReplace after a
// successful replace. A "" backup is a no-op.
func DiscardBackup(backup string) {
	if backup != "" {
		os.Remove(backup)
	}
}
