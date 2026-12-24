//go:build !unix

package spoolexporter

import (
	"io/fs"
	"os"
)

// Without a file's owner and link count nothing is removed, so no folder is
// trimmed here.
const trimSupported = false

func ownFile(fs.FileInfo) bool { return false }

func unlinked(*os.File) bool { return false }

func appendLine(string, []byte) error { return nil }

func createMarker(string) error { return nil }
