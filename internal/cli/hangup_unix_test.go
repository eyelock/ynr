//go:build unix

package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A hang-up cancels, so a query can remove its copy of the spool, but a process started ignoring
// SIGHUP, as under nohup, keeps ignoring it. Each case is a process of its own, since the
// disposition is inherited.
func TestHangUp(t *testing.T) {
	if os.Getenv("YNR_TEST_HANGUP") != "" {
		ctx, stop := withHangUp(context.Background())
		defer stop()
		if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
			fmt.Println("cancelled")
		case <-time.After(time.Second):
			fmt.Println("carried on")
		}
		return
	}
	for _, c := range []struct{ name, script, want string }{
		{"ignored", `trap "" HUP; exec "$0" "$@"`, "carried on"},
		{"not ignored", `exec "$0" "$@"`, "cancelled"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.name == "not ignored" && signal.Ignored(syscall.SIGHUP) {
				t.Skip("the tests were started ignoring SIGHUP")
			}
			cmd := exec.Command("sh", "-c", c.script, os.Args[0], "-test.run=^TestHangUp$")
			cmd.Env = append(os.Environ(), "YNR_TEST_HANGUP=1")
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), c.want) {
				t.Fatalf("want %q, got %v:\n%s", c.want, err, out)
			}
		})
	}
}
