// Package collector runs ynr's OpenTelemetry Collector: the spool receiver feeding an OTLP
// exporter, built from settings rather than a configuration file (ADR-001).
package collector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/provider/yamlprovider"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/debugexporter"
	"go.opentelemetry.io/collector/exporter/nopexporter"
	"go.opentelemetry.io/collector/exporter/otlphttpexporter"
	"go.opentelemetry.io/collector/otelcol"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/service/telemetry/otelconftelemetry"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/eyelock/ynr"
	"github.com/eyelock/ynr/internal/collector/spoolreceiver"
	"github.com/eyelock/ynr/internal/spool"
	"github.com/eyelock/ynr/internal/stamp"
)

// Settings are what ynr serve runs with.
type Settings struct {
	SpoolRoot    string
	PollInterval time.Duration
	MaxLine      int
	Identity     stamp.Identity
	// Store is the object store's URL, such as file:///home/me/.local/share/ynr/store. With a
	// store, it is what commits the spool, and the upstream is a best-effort copy (ADR-005).
	Store string
	// ShipAge and ShipBytes say how often each spool file's new lines are shipped to the store.
	ShipAge   time.Duration
	ShipBytes int64
	// SpoolCap caps the spool as a whole; zero takes the receiver's default.
	SpoolCap int64
	// RegistryTools are the tools whose telemetry registries ynr learns at startup, by bare name on
	// the PATH (ADR-007). Empty learns nothing.
	RegistryTools []string
	// Upstream is an OTLP/HTTP endpoint, such as http://localhost:4318.
	Upstream string
	// UpstreamHeaders are sent on every upstream export, such as an API key. See ParseHeaders.
	UpstreamHeaders map[string]string
	// UpstreamCompression is "gzip" or "none"; empty leaves the exporter's default (gzip).
	UpstreamCompression string
	// UpstreamCA, UpstreamCert and UpstreamKey are PEM file paths: the CA that signs the upstream's
	// certificate, and the client certificate and key to present to it. Empty uses the system roots.
	UpstreamCA, UpstreamCert, UpstreamKey string
	// Debug also prints a summary of everything shipped to stderr, and the Collector's info logs.
	Debug bool
	// once is set by RunOnce.
	once bool
}

// Factories are the components ynr's Collector carries.
func Factories() (otelcol.Factories, error) { return factories() }

func factories(opts ...spoolreceiver.Option) (otelcol.Factories, error) {
	receivers, err := otelcol.MakeFactoryMap[receiver.Factory](spoolreceiver.NewFactory(opts...))
	if err != nil {
		return otelcol.Factories{}, err
	}
	exporters, err := otelcol.MakeFactoryMap[exporter.Factory](otlphttpexporter.NewFactory(), debugexporter.NewFactory(), nopexporter.NewFactory())
	if err != nil {
		return otelcol.Factories{}, err
	}
	return otelcol.Factories{
		Receivers: receivers,
		Exporters: exporters,
		Telemetry: otelconftelemetry.NewFactory(),
	}, nil
}

// upstreamQueueSize bounds the in-memory queue of a long-running serve's best-effort upstream copy.
const upstreamQueueSize = 1000

// Config builds the Collector's configuration. It is JSON, which is also YAML.
func Config(s Settings) (string, error) {
	if s.Upstream == "" && s.Store == "" {
		return "", errors.New("nowhere to ship: set a store, an upstream OTLP endpoint, or both")
	}
	exporters := []string{}
	exp := map[string]any{}
	if s.Upstream != "" {
		exporters = append(exporters, "otlp_http")
		// The Collector requires initial_interval <= max_interval <= max_elapsed_time, and its
		// defaults (5s, 30s) do not fit under a short bound, so all three are set.
		retry := map[string]any{"enabled": true, "initial_interval": "5s", "max_interval": "30s", "max_elapsed_time": "30s"}
		if s.Store != "" {
			// A best-effort copy: a short retry, so a slow upstream delays shipping little.
			retry = map[string]any{"enabled": true, "initial_interval": "1s", "max_interval": "2s", "max_elapsed_time": "5s"}
		}
		// Synchronous: without a store, a line is committed only once the upstream has
		// accepted it (ADR-004). One pass is synchronous with a store too: its whole backlog
		// arrives at once, which a queue would mostly drop.
		queue := map[string]any{"enabled": false}
		if s.Store != "" && !s.once {
			// A best-effort copy never holds the spool back (ADR-004): the line is queued and
			// retried off the reader's path, and a full queue drops the copy rather than blocking.
			queue = map[string]any{"enabled": true, "num_consumers": 1, "queue_size": upstreamQueueSize, "block_on_overflow": false}
		}
		up := map[string]any{
			"endpoint":         s.Upstream,
			"sending_queue":    queue,
			"retry_on_failure": retry,
		}
		if len(s.UpstreamHeaders) > 0 {
			up["headers"] = s.UpstreamHeaders
		}
		if s.UpstreamCompression != "" {
			up["compression"] = s.UpstreamCompression
		}
		tls := map[string]any{}
		for k, v := range map[string]string{"ca_file": s.UpstreamCA, "cert_file": s.UpstreamCert, "key_file": s.UpstreamKey} {
			if v != "" {
				tls[k] = v
			}
		}
		if len(tls) > 0 {
			up["tls"] = tls
		}
		exp["otlp_http"] = up
	}
	if s.Debug {
		exporters = append(exporters, "debug")
		exp["debug"] = map[string]any{"verbosity": "basic"}
	}
	if len(exporters) == 0 {
		// The store is written by the receiver itself; a pipeline still needs an exporter.
		exporters = append(exporters, "nop")
		exp["nop"] = map[string]any{}
	}
	// The Collector's own log is quiet unless asked: warnings and errors, and with Debug the
	// startup and shutdown chatter too.
	logLevel := "warn"
	if s.Debug {
		logLevel = "info"
	}
	pipe := map[string]any{"receivers": []string{spoolreceiver.Type.String()}, "exporters": exporters}
	cfg := map[string]any{
		"receivers": map[string]any{
			spoolreceiver.Type.String(): map[string]any{
				"root":               s.SpoolRoot,
				"poll_interval":      s.PollInterval.String(),
				"max_line":           s.MaxLine,
				"collector_id":       s.Identity.ID,
				"collector_instance": s.Identity.Instance,
				"store":              s.Store,
				"ship_age":           shipAge(s).String(),
				"ship_bytes":         shipBytes(s),
				"spool_cap":          spoolCap(s),
				"registry_tools":     registryTools(s),
			},
		},
		"exporters": exp,
		"service": map[string]any{
			"telemetry": map[string]any{
				"metrics": map[string]any{"level": "none"},
				"logs":    map[string]any{"level": logLevel},
			},
			"pipelines": map[string]any{"traces": pipe, "logs": pipe, "metrics": pipe},
		},
	}
	b, err := json.Marshal(cfg)
	return string(b), err
}

// Run runs the Collector until ctx is done.
func Run(ctx context.Context, s Settings) error {
	return run(ctx, ctx, s, Factories, nil)
}

// RunOnce ships everything the spool holds, applies the spool cap and returns, with the reader's
// counts. An error means lines were left unshipped; the cap is applied either way.
func RunOnce(ctx context.Context, s Settings) (spool.Snapshot, error) {
	s.once = true
	stop, cancel := context.WithCancel(ctx)
	defer cancel()
	ready := make(chan struct{})
	var counts spool.Snapshot
	shipped := errors.New("stopped before the spool was read")
	done := func(c spool.Snapshot, err error) {
		counts, shipped = c, err
		// Stopping is left to another goroutine: Shutdown waits for the receiver, which is
		// waiting for this call to return.
		cancel()
	}
	once := func() (otelcol.Factories, error) { return factories(spoolreceiver.Once(ready, done)) }
	// The Collector's context is never cancelled: cancelling it fails the logger's shutdown, which
	// would read as a failed shipment. It is stopped by Shutdown.
	err := run(context.WithoutCancel(ctx), stop, s, once, ready)
	if err != nil {
		return counts, err
	}
	return counts, shipped
}

// run runs the Collector until stop is done, and closes ready, if given, once it has started.
func run(ctx, stop context.Context, s Settings, build func() (otelcol.Factories, error), ready chan<- struct{}) error {
	cfg, err := Config(s)
	if err != nil {
		return err
	}
	col, err := otelcol.NewCollector(otelcol.CollectorSettings{
		Factories: build,
		BuildInfo: component.BuildInfo{Command: "ynr", Description: "ynr serve", Version: ynr.Version},
		// ynr handles signals itself, through ctx.
		DisableGracefulShutdown: true,
		LoggingOptions:          []zap.Option{zap.WrapCore(ynrLog)},
		ConfigProviderSettings: otelcol.ConfigProviderSettings{
			ResolverSettings: confmap.ResolverSettings{
				URIs:              []string{"yaml:" + cfg},
				ProviderFactories: []confmap.ProviderFactory{yamlprovider.NewFactory()},
			},
		},
	})
	if err != nil {
		return fmt.Errorf("collector: %w", err)
	}
	unwatch := context.AfterFunc(stop, col.Shutdown)
	defer unwatch()
	if ready != nil {
		returned := make(chan struct{})
		defer close(returned)
		go func() {
			tick := time.NewTicker(5 * time.Millisecond)
			defer tick.Stop()
			for col.GetState() != otelcol.StateRunning {
				select {
				case <-returned:
					return
				case <-tick.C:
				}
			}
			close(ready)
		}()
	}
	return col.Run(ctx)
}

// ynrLog writes the Collector's own log in ynr's form: "ynr: collector warn: message", with no
// timestamp, caller or resource, at the level the Collector was configured for.
func ynrLog(orig zapcore.Core) zapcore.Core {
	enc := zapcore.NewConsoleEncoder(zapcore.EncoderConfig{
		LevelKey:         "level",
		MessageKey:       "msg",
		ConsoleSeparator: " ",
		LineEnding:       zapcore.DefaultLineEnding,
		EncodeLevel: func(l zapcore.Level, e zapcore.PrimitiveArrayEncoder) {
			e.AppendString("ynr: collector " + l.String() + ":")
		},
	})
	return noResource{zapcore.NewCore(enc, zapcore.Lock(os.Stderr), orig)}
}

// noResource drops the "resource" field the Collector attaches to every record, which names the
// process ynr already is.
type noResource struct{ zapcore.Core }

func (c noResource) With(fields []zapcore.Field) zapcore.Core {
	kept := fields[:0:0]
	for _, f := range fields {
		if f.Key != "resource" {
			kept = append(kept, f)
		}
	}
	return noResource{c.Core.With(kept)}
}

func (c noResource) Check(e zapcore.Entry, ce *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if c.Enabled(e.Level) {
		return ce.AddCore(e, c)
	}
	return ce
}

func shipAge(s Settings) time.Duration {
	if s.ShipAge > 0 {
		return s.ShipAge
	}
	return 15 * time.Second
}

func shipBytes(s Settings) int64 {
	if s.ShipBytes > 0 {
		return s.ShipBytes
	}
	return 16 << 20
}

func spoolCap(s Settings) int64 {
	if s.SpoolCap > 0 {
		return s.SpoolCap
	}
	return spoolreceiver.DefaultSpoolCap
}

// registryTools is the list as a non-nil slice, so the configuration always has a list.
func registryTools(s Settings) []string {
	if s.RegistryTools == nil {
		return []string{}
	}
	return s.RegistryTools
}
