package fsutil

import (
	"fmt"
	"io"
	"os"
)

// MoveFileIntoPlace renames src onto dst, falling back to copy+delete when
// src and dst live on different filesystems (temp dirs and the data dir
// frequently do). The source file is always consumed: on success it has been
// renamed away, on failure it is removed.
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

	dstFile, err := os.Create(dst)
	if err != nil {
		os.Remove(src)
		return fmt.Errorf("failed to create destination file: %w", err)
	}
	defer dstFile.Close()

	if _, err := io.Copy(dstFile, srcFile); err != nil {
		os.Remove(src)
		os.Remove(dst)
		return fmt.Errorf("failed to move file into place: %w", err)
	}
	os.Remove(src)
	return nil
}
