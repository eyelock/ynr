package spool

import (
	"path/filepath"
	"testing"
)

// A relative XDG_STATE_HOME is ignored (ynh's telemetry spec 7.2): the writers ignore it, so a
// root under it would be a spool nothing writes to.
func TestDefaultRootIgnoresARelativeXDGStateHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	fallback := filepath.Join(home, ".local", "state", "ynr", "spool")
	state := t.TempDir()
	for value, want := range map[string]string{
		"":               fallback,
		"state":          fallback,
		"./state":        fallback,
		"~/.local/state": fallback,
		state:            filepath.Join(state, "ynr", "spool"),
	} {
		t.Setenv("XDG_STATE_HOME", value)
		got, err := DefaultRoot()
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("XDG_STATE_HOME=%q: root %q, want %q", value, got, want)
		}
	}
}
