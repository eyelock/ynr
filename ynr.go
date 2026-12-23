// Package ynr holds what the whole binary shares: its version, capabilities and build.
package ynr

import "embed"

// Version is set at build time with -ldflags "-X github.com/eyelock/ynr.Version=<version>".
var Version = "dev"

// Capabilities is the version of what this ynr can do. Tools and the conformance check compare
// against it before relying on an ability (ADR-004).
//
// 0.2.0: ynr relay keeps only the verified attribute names on Claude Code's records and drops their
// raw error strings, so Claude Code's tool details may be on behind it (ADR-006 rule 10).
const Capabilities = "0.2.0"

// TelemetryRegistry is telemetry/registry, ynr's OpenTelemetry Weaver registry (ADR-007): the
// names ynr itself writes under the ynr. prefix. `ynr telemetry registry --format json` prints it.
//
//go:embed telemetry/registry/*.yaml
var TelemetryRegistry embed.FS
