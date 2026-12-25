//go:build unix

package spoolexporter

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

const trimSupported = true

// ownFile reports whether fi, from Lstat, is a regular file with one link,
// owned by this user: the only kind a writer counts or removes.
func ownFile(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && fi.Mode().IsRegular() && st.Nlink == 1 && int(st.Uid) == os.Geteuid()
}

// unlinked reports whether the open file has been removed from its folder.
func unlinked(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Nlink == 0
}

// appendLine appends line to path with one write, never through a link.
func appendLine(path string, line []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(line)
	return errors.Join(err, f.Close())
}

// createMarker makes sure the empty file at path exists.
func createMarker(path string) error {
	f, err := createExclusive(path)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return f.Close()
}
