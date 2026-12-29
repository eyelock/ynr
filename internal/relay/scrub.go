package relay

import (
	"path/filepath"
	"regexp"
	"strings"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/eyelock/ynr/internal/names"
	"github.com/eyelock/ynr/internal/shellprog"
)

// Stripped names the attributes the relay always drops, wherever they appear: a person's email
// address and full name, the working directory, and the host and process attributes that name
// the machine or the user on it, and the tool details (tool_input, tool_parameters) Claude Code adds
// under OTEL_LOG_TOOL_DETAILS=1: commands, file paths and arguments, so no part of them may reach
// the spool (ADR-006 rule 10). A vendor
// CLI sends them and not every vendor can be told not to (Codex sends cwd and host.name), so the
// relay enforces ADR-006's "no content" rule for them at one point, for every vendor.
//
// A shell call's program name (shellprog.Attribute) is not on this list: it has a value rule
// instead, in attrs, which also drops an incoming names.AttrShellProgram, a name only this relay
// sets (shellPrograms derives it from full_command before the scrub drops that).
var Stripped = []string{
	"user.email",
	"user.full_name",
	"cwd",
	"host.name",
	"host.id",
	"host.ip",
	"host.mac",
	"process.owner",
	"process.command",
	"process.command_line",
	"process.command_args",
	"process.executable.path",
	"tool_input",
	"tool_parameters",
	// Content Claude Code puts on its spans and events: the prompt, the reply, the request context,
	// the command line and the tool schemas. ynr strips them itself, whatever the vendor redacts.
	"user_prompt",
	"prompt_text",
	"prompt",
	"response",
	"llm_request.context",
	"full_command",
	"gen_ai.tool.definitions",
	// Prompts and task text under other names.
	"gen_ai.prompt",
	"gen_ai.completion",
	"gen_ai.input.messages",
	"gen_ai.output.messages",
	"gen_ai.system_instructions",
	"request_text",
	"response_text",
	"task",
	"task_text",
	"task_description",
	"task.description",
	// Tool inputs and outputs: Codex sends arguments and output on its tool results.
	"arguments",
	"output",
	"input",
	"function_args",
	"gen_ai.tool.call.arguments",
	"gen_ai.tool.call.result",
	// Error message text. error.type, error_type, error_class and error_code say what kind of
	// failure it was, and are kept.
	"error",
	"error.message",
	"error_message",
	"exception.message",
	"exception.stacktrace",
	// File paths, under the home folder or not.
	"file_path",
	"file.path",
	"path",
	"directory",
	"code.filepath",
	"code.file.path",
	"code.stacktrace",
	// The working directory under its semantic-convention name.
	"process.working_directory",
}

// email matches a value that is an email address and nothing else. Only a whole value counts, so a
// sentence or a URL that mentions one is left alone.
var email = regexp.MustCompile(`^[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}$`)

// scrubber drops the Stripped attributes, any attribute whose string value is an email address,
// and any whose string value is the user's home folder or an absolute path under it, from resources, scopes, spans, span events and links,
// metric data points and exemplars, and log records. A map value is scrubbed key by key; a list
// holding such a path is dropped whole.
// It also clears every span status message and every log body that is not the record's event name:
// both are free text.
//
// Claude Code's records are also held to an allow-list, since its tool details may be on: see
// verified.
type scrubber struct {
	names map[string]bool
	home  string  // cleaned, without a trailing separator; empty when unknown or the root
	hash  *hasher // nil without a key: the account ids are then dropped
	// unknown counts the names on Claude Code's records that are not on ClaudeCodeAttributes.
	unknown unknownSet
}

// verified holds m, an already scrubbed attribute map of a Claude Code record, to the names on
// ClaudeCodeAttributes, and returns how many it dropped. A name that is not on the list is counted
// by name, never value, then dropped; so is a value that is not a scalar or a
// list of scalars, which would carry names nobody has read.
//
// res is the record's own scrubbed resource. Claude Code copies resource attributes, run labels
// among them, onto every record, so a name that res holds with the same value is such a copy: it
// is dropped like any unlisted name, but not counted, as the resource still carries it.
func (s *scrubber) verified(m, res pcommon.Map) int {
	n := 0
	m.RemoveIf(func(k string, v pcommon.Value) bool {
		known := ClaudeCodeAttributes[k]
		if !known {
			if rv, ok := res.Get(k); !ok || !rv.Equal(v) {
				s.unknown.add(k)
			}
		}
		if known && scalars(v) {
			return false
		}
		n++
		return true
	})
	return n
}

func claudeScope(name string) bool { return strings.HasPrefix(name, claudeCodeScope) }

func newScrubber(home string) *scrubber {
	s := &scrubber{names: make(map[string]bool, len(Stripped))}
	for _, n := range Stripped {
		s.names[n] = true
	}
	if home != "" && filepath.IsAbs(home) {
		if h := filepath.Clean(home); h != string(filepath.Separator) {
			s.home = h
		}
	}
	return s
}

// underHome reports whether v is the home folder or an absolute path under it.
func (s *scrubber) underHome(v string) bool {
	if s.home == "" {
		return false
	}
	return v == s.home || strings.HasPrefix(v, s.home+string(filepath.Separator))
}

var accountID = func() map[string]bool {
	m := make(map[string]bool, len(AccountIDs))
	for _, k := range AccountIDs {
		m[k] = true
	}
	return m
}()

// attrs scrubs m in place and returns how many attributes it dropped.
func (s *scrubber) attrs(m pcommon.Map) int {
	n := 0
	m.RemoveIf(func(k string, v pcommon.Value) bool {
		// Only this relay sets it, after the scrub: a sender's is dropped whatever its value.
		if k == names.AttrShellProgram {
			n++
			return true
		}
		// Kept only as a whole string on ynr's own list, whatever the vendor and the record.
		if k == shellprog.Attribute {
			if v.Type() == pcommon.ValueTypeStr && shellprog.Known(v.Str()) {
				return false
			}
			n++
			return true
		}
		if s.names[k] || s.drop(v, &n) {
			n++
			return true
		}
		if accountID[k] {
			// Fail closed: with no key, or nothing to hash, the id goes.
			if s.hash == nil || v.AsString() == "" {
				n++
				return true
			}
			v.SetStr(s.hash.hash(v.AsString()))
		}
		return false
	})
	return n
}

// record scrubs the attributes of one record (not a resource or a scope), holding Claude Code's to
// the verified list as well. res is the record's resource, already scrubbed.
func (s *scrubber) record(m, res pcommon.Map, claude bool) int {
	n := s.attrs(m)
	if claude {
		n += s.verified(m, res)
	}
	return n
}

// drop reports whether v must go, scrubbing a map value in place and counting what it drops.
func (s *scrubber) drop(v pcommon.Value, n *int) bool {
	switch v.Type() {
	case pcommon.ValueTypeStr:
		return s.underHome(v.Str()) || email.MatchString(v.Str())
	case pcommon.ValueTypeMap:
		*n += s.attrs(v.Map())
	case pcommon.ValueTypeSlice:
		sl := v.Slice()
		for i := range sl.Len() {
			if e := sl.At(i); e.Type() == pcommon.ValueTypeMap {
				*n += s.attrs(e.Map())
			} else if s.drop(e, n) {
				return true
			}
		}
	}
	return false
}

func (s *scrubber) traces(td ptrace.Traces) int {
	n := 0
	for _, rs := range td.ResourceSpans().All() {
		res := rs.Resource().Attributes()
		n += s.attrs(res)
		for _, ss := range rs.ScopeSpans().All() {
			n += s.attrs(ss.Scope().Attributes())
			claude := claudeScope(ss.Scope().Name())
			for _, sp := range ss.Spans().All() {
				n += s.record(sp.Attributes(), res, claude)
				for _, ev := range sp.Events().All() {
					n += s.record(ev.Attributes(), res, claude)
				}
				for _, l := range sp.Links().All() {
					n += s.record(l.Attributes(), res, claude)
				}
				// The message of a failed span is free text, an error string.
				sp.Status().SetMessage("")
			}
		}
	}
	return n
}

func (s *scrubber) logs(ld plog.Logs) int {
	n := 0
	for _, rl := range ld.ResourceLogs().All() {
		res := rl.Resource().Attributes()
		n += s.attrs(res)
		for _, sl := range rl.ScopeLogs().All() {
			n += s.attrs(sl.Scope().Attributes())
			claude := claudeScope(sl.Scope().Name())
			for _, lr := range sl.LogRecords().All() {
				n += s.record(lr.Attributes(), res, claude)
				scrubBody(lr)
			}
		}
	}
	return n
}

// scrubBody empties a log body unless it only repeats the record's event name, as Claude Code's
// does ("claude_code.tool_result" for event.name "tool_result"). Any other body is free text or a
// structure, and may hold a prompt, a tool's output or an error message.
func scrubBody(lr plog.LogRecord) {
	b := lr.Body()
	if b.Type() == pcommon.ValueTypeEmpty {
		return
	}
	if b.Type() == pcommon.ValueTypeStr {
		text := b.Str()
		if text != "" && text == lr.EventName() {
			return
		}
		if v, ok := lr.Attributes().Get("event.name"); ok && v.Str() != "" &&
			(text == v.Str() || text == "claude_code."+v.Str()) {
			return
		}
	}
	b.SetStr("")
}

func (s *scrubber) metrics(md pmetric.Metrics) int {
	n := 0
	for _, rm := range md.ResourceMetrics().All() {
		res := rm.Resource().Attributes()
		n += s.attrs(res)
		for _, sm := range rm.ScopeMetrics().All() {
			n += s.attrs(sm.Scope().Attributes())
			claude := claudeScope(sm.Scope().Name())
			for _, m := range sm.Metrics().All() {
				n += s.metric(m, res, claude)
			}
		}
	}
	return n
}

func (s *scrubber) metric(m pmetric.Metric, res pcommon.Map, claude bool) int {
	n := 0
	point := func(a pcommon.Map) { n += s.record(a, res, claude) }
	exemplars := func(es pmetric.ExemplarSlice) {
		for _, e := range es.All() {
			n += s.record(e.FilteredAttributes(), res, claude)
		}
	}
	switch m.Type() {
	case pmetric.MetricTypeGauge:
		for _, dp := range m.Gauge().DataPoints().All() {
			point(dp.Attributes())
			exemplars(dp.Exemplars())
		}
	case pmetric.MetricTypeSum:
		for _, dp := range m.Sum().DataPoints().All() {
			point(dp.Attributes())
			exemplars(dp.Exemplars())
		}
	case pmetric.MetricTypeHistogram:
		for _, dp := range m.Histogram().DataPoints().All() {
			point(dp.Attributes())
			exemplars(dp.Exemplars())
		}
	case pmetric.MetricTypeExponentialHistogram:
		for _, dp := range m.ExponentialHistogram().DataPoints().All() {
			point(dp.Attributes())
			exemplars(dp.Exemplars())
		}
	case pmetric.MetricTypeSummary:
		for _, dp := range m.Summary().DataPoints().All() {
			point(dp.Attributes())
		}
	}
	n += s.attrs(m.Metadata())
	return n
}
