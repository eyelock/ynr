package relay

import (
	"strings"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
)

// OpenCode gets an allow-list, not the strip list: for a one-word reply it sends about a thousand
// spans and ninety log records, most holding paths under the home folder, and one holding the whole
// command line, prompt included. Only the model call is kept (verified on OpenCode 2.5.1). The list
// applies to every record on /opencode/v1/..., and, on the ordinary /v1 paths, to records whose
// service.name is opencode.
const (
	openCodeService = "opencode"
	// openCodeModelCall is the span of one model call. OpenCode sends one for each attempt, so a
	// retried call has one for the failed attempt, without usage, and one for the retry.
	openCodeModelCall = "SessionStep.attempt"
)

// openCodeSpanAttrs are the only attributes a model call keeps.
var openCodeSpanAttrs = map[string]bool{
	"session.id":                               true,
	"gen_ai.provider.name":                     true,
	"gen_ai.request.model":                     true,
	"gen_ai.agent.name":                        true,
	"gen_ai.response.finish_reasons":           true,
	"gen_ai.usage.input_tokens":                true,
	"gen_ai.usage.output_tokens":               true,
	"gen_ai.usage.cache_read.input_tokens":     true,
	"gen_ai.usage.cache_creation.input_tokens": true,
	"opencode.usage.cost_usd":                  true,
	"opencode.llm.first_output_ms":             true,
}

// openCodeResourceAttr reports whether a model call's resource keeps the attribute: the service,
// and what ynh sets, which includes the run labels (ynh.label.*).
func openCodeResourceAttr(k string) bool {
	return k == "service.name" || k == "service.version" || strings.HasPrefix(k, "ynh.")
}

func isOpenCode(resource pcommon.Resource) bool {
	v, ok := resource.Attributes().Get("service.name")
	return ok && v.Str() == openCodeService
}

// copyAllowed copies the allowed attributes of from into to. A value is copied only when it is a
// scalar or a list of scalars, so an allowed name cannot carry a structure nobody has read.
func copyAllowed(from, to pcommon.Map, allowed func(string) bool) {
	for k, v := range from.All() {
		if allowed(k) && scalars(v) {
			v.CopyTo(to.PutEmpty(k))
		}
	}
}

func scalars(v pcommon.Value) bool {
	switch v.Type() {
	case pcommon.ValueTypeMap, pcommon.ValueTypeBytes:
		return false
	case pcommon.ValueTypeSlice:
		for _, e := range v.Slice().All() {
			if t := e.Type(); t == pcommon.ValueTypeSlice || !scalars(e) {
				return false
			}
		}
	}
	return true
}

// appendModelCalls appends to out what is kept of rs, and returns how many of its spans were
// dropped. A kept span is built afresh, so anything not copied here does not reach the spool: no
// events (an exception event can hold content), links, trace state, status message or scope, and
// no parent id, since the parent is never kept.
func appendModelCalls(rs ptrace.ResourceSpans, out ptrace.ResourceSpansSlice) (dropped int) {
	var kept ptrace.SpanSlice
	found := false
	for _, ss := range rs.ScopeSpans().All() {
		for _, sp := range ss.Spans().All() {
			if sp.Name() != openCodeModelCall {
				dropped++
				continue
			}
			if !found {
				n := out.AppendEmpty()
				copyAllowed(rs.Resource().Attributes(), n.Resource().Attributes(), openCodeResourceAttr)
				kept = n.ScopeSpans().AppendEmpty().Spans()
				found = true
			}
			c := kept.AppendEmpty()
			c.SetName(openCodeModelCall)
			c.SetTraceID(sp.TraceID())
			c.SetSpanID(sp.SpanID())
			c.SetKind(sp.Kind())
			c.SetStartTimestamp(sp.StartTimestamp())
			c.SetEndTimestamp(sp.EndTimestamp())
			c.Status().SetCode(sp.Status().Code())
			copyAllowed(sp.Attributes(), c.Attributes(), func(k string) bool { return openCodeSpanAttrs[k] })
		}
	}
	return dropped
}

// filterTraces applies the allow-list to OpenCode's resources in td: all of them when all is set,
// which is the /opencode path, otherwise those whose service.name is opencode.
func (r *Relay) filterTraces(td ptrace.Traces, all bool) ptrace.Traces {
	out := ptrace.NewTraces()
	for _, rs := range td.ResourceSpans().All() {
		if all || isOpenCode(rs.Resource()) {
			r.openCodeDropped.Add(int64(appendModelCalls(rs, out.ResourceSpans())))
			continue
		}
		rs.MoveTo(out.ResourceSpans().AppendEmpty())
	}
	return out
}

// dropLogs removes OpenCode's log records from ld, all of them when all is set, and counts them.
func (r *Relay) dropLogs(ld plog.Logs, all bool) {
	before := ld.LogRecordCount()
	ld.ResourceLogs().RemoveIf(func(rl plog.ResourceLogs) bool { return all || isOpenCode(rl.Resource()) })
	r.openCodeDropped.Add(int64(before - ld.LogRecordCount()))
}

// dropMetrics removes OpenCode's data points from md, all of them when all is set, and counts them.
func (r *Relay) dropMetrics(md pmetric.Metrics, all bool) {
	before := md.DataPointCount()
	md.ResourceMetrics().RemoveIf(func(rm pmetric.ResourceMetrics) bool { return all || isOpenCode(rm.Resource()) })
	r.openCodeDropped.Add(int64(before - md.DataPointCount()))
}

func (r *Relay) decodeOpenCodeTraces(b []byte, js bool) ([]byte, int, error) {
	req := ptraceotlp.NewExportRequest()
	if err := unmarshal(req.UnmarshalJSON, req.UnmarshalProto, b, js); err != nil {
		return nil, 0, err
	}
	return r.writeTraces(r.filterTraces(req.Traces(), true))
}

// decodeOpenCodeLogs and decodeOpenCodeMetrics accept a request and keep nothing of it.
func (r *Relay) decodeOpenCodeLogs(b []byte, js bool) ([]byte, int, error) {
	req := plogotlp.NewExportRequest()
	if err := unmarshal(req.UnmarshalJSON, req.UnmarshalProto, b, js); err != nil {
		return nil, 0, err
	}
	r.dropLogs(req.Logs(), true)
	return nil, 0, nil
}

func (r *Relay) decodeOpenCodeMetrics(b []byte, js bool) ([]byte, int, error) {
	req := pmetricotlp.NewExportRequest()
	if err := unmarshal(req.UnmarshalJSON, req.UnmarshalProto, b, js); err != nil {
		return nil, 0, err
	}
	r.dropMetrics(req.Metrics(), true)
	return nil, 0, nil
}
