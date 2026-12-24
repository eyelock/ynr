package spool

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// AbandonedAfter is how long an open file in local/ or factory/ goes unwritten before it counts
// as closed: its writer was killed and will never rename it (ADR-004). It is days, not minutes,
// because a writer whose file is deleted goes on writing to it and loses those records.
const AbandonedAfter = 7 * 24 * time.Hour

// relayFilePrefix starts the name of each file of the ynr relay with this pid.
func relayFilePrefix(pid int) string { return "ynr-relay-" + strconv.Itoa(pid) + "-" }

// abandoned reports whether the open file at path, last written at mod, counts as closed. Run and
// service folders are left as they are. So is the open file of a standing relay that holds its
// folder's lock, which writes only when something is sent to it; a lock that cannot be read
// leaves every relay file alone.
func (r *Reader) abandoned(w Writer, path string, mod time.Time) bool {
	name := filepath.Base(path)
	if (w.Class != Local && w.Class != Factory) || !strings.HasSuffix(name, OpenSuffix) || r.now().Sub(mod) < AbandonedAfter {
		return false
	}
	if !strings.HasPrefix(name, "ynr-relay-") {
		return true
	}
	h, err := RelayHolder(w.Dir)
	if err != nil {
		return false
	}
	return h == nil || (h.PID != 0 && !strings.HasPrefix(name, relayFilePrefix(h.PID)))
}

// stillAbandoned checks an abandoned file again just before it is removed: a writer that was only
// quiet may have written since, or a relay taken its lock.
func (r *Reader) stillAbandoned(w Writer, path string, size int64) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().IsRegular() && fi.Size() == size && r.abandoned(w, path, fi.ModTime())
}
