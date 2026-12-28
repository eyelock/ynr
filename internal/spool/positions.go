package spool

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// positions records how far each spool file has been committed, in the spool's state folder,
// which only ynr writes. A key is made by positionKey.
type positions struct {
	path  string
	Files map[string]int64 `json:"files"`
	// byInode is the keys in Files written by an earlier ynr, by the inode they name, made at
	// the first lookup that needs it. Nothing adds such a key once the positions are loaded.
	byInode map[string][]string
}

func loadPositions(root string) (*positions, error) {
	p := &positions{path: filepath.Join(root, StateDir, "positions.json"), Files: map[string]int64{}}
	b, err := os.ReadFile(p.path)
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, p); err != nil {
		// A damaged state file means re-reading from the start: shipping is at least once.
		p.Files = map[string]int64{}
	}
	if p.Files == nil {
		p.Files = map[string]int64{}
	}
	return p, nil
}

// save writes the positions atomically: a temporary file renamed over the old one. A follower's
// positions have no path and are never saved.
func (p *positions) save() error {
	if p.path == "" {
		return nil
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	tmp := p.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p.path)
}

// positionKey names a file's position by its source, which survives the rename on close, and
// its inode, which tells a replaced file from the one that was read. It leaves the device number
// out, which a reboot can change.
func positionKey(source string, id identity) string { return fmt.Sprintf("%s:%d", source, id.Ino) }

// lookup returns a file's committed offset. A positions.json written by an earlier ynr keys a
// file by "<device>:<inode>"; such an entry is used if the file is at least as long as its
// offset, whatever the device. Where several devices have the inode, the file's current device
// wins, and otherwise the smallest offset, so lines are read again rather than skipped.
func (p *positions) lookup(key string, id identity, size int64) (int64, bool) {
	if off, ok := p.Files[key]; ok {
		return off, true
	}
	if off, ok := p.Files[fmt.Sprintf("%d:%d", id.Dev, id.Ino)]; ok {
		return off, true
	}
	if p.byInode == nil {
		p.indexByInode()
	}
	if len(p.byInode) == 0 {
		return 0, false
	}
	var best int64
	found := false
	for _, k := range p.byInode[strconv.FormatUint(id.Ino, 10)] {
		off, ok := p.Files[k]
		if !ok || off > size {
			continue // forgotten since, or not this file's
		}
		if !found || off < best {
			best, found = off, true
		}
	}
	return best, found
}

// indexByInode reads the "<device>:<inode>" keys once: a lookup that scanned every entry for
// each file took most of the time to read a large spool.
func (p *positions) indexByInode() {
	p.byInode = map[string][]string{}
	for k := range p.Files {
		dev, ino, ok := strings.Cut(k, ":")
		if !ok {
			continue
		}
		if _, err := strconv.ParseUint(dev, 10, 64); err != nil {
			continue
		}
		p.byInode[ino] = append(p.byInode[ino], k)
	}
}

// prune forgets files that no longer exist.
func (p *positions) prune(seen map[string]bool) {
	for k := range p.Files {
		if !seen[k] {
			delete(p.Files, k)
		}
	}
}
