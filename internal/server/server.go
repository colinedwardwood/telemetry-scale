package server

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/colin/telemetry-scale/internal/meter"
	"github.com/colin/telemetry-scale/internal/prompb"
	writev2 "github.com/colin/telemetry-scale/internal/writev2"
	"github.com/golang/snappy"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"google.golang.org/grpc"
	_ "google.golang.org/grpc/encoding/gzip" // Alloy/OTel exporters often send gzip
	"google.golang.org/protobuf/encoding/protowire"
)

type Server struct {
	meter        *meter.Meter
	mux          *http.ServeMux
	maxBodyBytes int64
}

func New(m *meter.Meter) *Server {
	return NewWithLimits(m, 16<<20)
}

func NewWithLimits(m *meter.Meter, maxBodyBytes int64) *Server {
	if maxBodyBytes <= 0 {
		maxBodyBytes = 16 << 20
	}
	s := &Server{meter: m, mux: http.NewServeMux(), maxBodyBytes: maxBodyBytes}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) GRPCServer() *grpc.Server {
	gs := grpc.NewServer(
		grpc.MaxRecvMsgSize(int(s.maxBodyBytes)),
		grpc.MaxSendMsgSize(4<<20),
	)
	pmetricotlp.RegisterGRPCServer(gs, &metricsGRPC{meter: s.meter})
	plogotlp.RegisterGRPCServer(gs, &logsGRPC{meter: s.meter})
	ptraceotlp.RegisterGRPCServer(gs, &tracesGRPC{meter: s.meter})
	return gs
}

func ListenAndServeGRPC(addr string, gs *grpc.Server) error {
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return gs.Serve(lis)
}

func (s *Server) routes() {
	s.mux.HandleFunc("/api/prom/push", s.handleRemoteWrite)
	s.mux.HandleFunc("/api/v1/write", s.handleRemoteWrite)
	s.mux.HandleFunc("/loki/api/v1/push", s.handleLokiPush)
	s.mux.HandleFunc("/otlp/v1/metrics", s.handleOTLPMetrics)
	s.mux.HandleFunc("/v1/metrics", s.handleOTLPMetrics)
	s.mux.HandleFunc("/otlp/v1/logs", s.handleOTLPLogs)
	s.mux.HandleFunc("/v1/logs", s.handleOTLPLogs)
	s.mux.HandleFunc("/otlp/v1/traces", s.handleOTLPTraces)
	s.mux.HandleFunc("/v1/traces", s.handleOTLPTraces)
	s.mux.HandleFunc("/report", s.handleReport)
	s.mux.HandleFunc("/metrics", s.handleMetrics)
	s.mux.HandleFunc("/ready", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
}

func (s *Server) handleRemoteWrite(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed: use POST", http.StatusMethodNotAllowed)
		return
	}

	body, err := s.readBody(r)
	if err != nil {
		writeRequestError(w, err)
		return
	}
	decoded, err := decodeSnappyCapped(body, s.maxBodyBytes)
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			writeRequestError(w, err)
			return
		}
		http.Error(w, "remote_write body must be snappy block-encoded protobuf", http.StatusBadRequest)
		return
	}

	tenant := tenantFromRequest(r)
	points, err := decodeRemoteWrite(decoded, r.Header.Get("Content-Type"), tenant)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.meter.ObserveMetrics(points)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleLokiPush(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed: use POST", http.StatusMethodNotAllowed)
		return
	}

	body, err := s.readBody(r)
	if err != nil {
		writeRequestError(w, err)
		return
	}

	contentType := r.Header.Get("Content-Type")
	var streams []lokiStream
	if strings.Contains(contentType, "json") {
		var req lokiJSONPush
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "invalid Loki JSON push body", http.StatusBadRequest)
			return
		}
		streams = req.Streams
	} else {
		decoded, err := decodeSnappyCapped(body, s.maxBodyBytes)
		if err != nil {
			if errors.Is(err, errBodyTooLarge) {
				writeRequestError(w, err)
				return
			}
			http.Error(w, "Loki protobuf push must be snappy block-encoded (or send Content-Type: application/json)", http.StatusBadRequest)
			return
		}
		parsed, err := parseLokiPushProto(decoded)
		if err != nil {
			http.Error(w, "invalid Loki protobuf push body", http.StatusBadRequest)
			return
		}
		streams = parsed
	}

	tenant := tenantFromRequest(r)
	for _, stream := range streams {
		labels := meter.LabelsFromString(stream.Stream)
		labels["tenant"] = tenant
		var lines, bytes int64
		for _, entry := range stream.Values {
			lines++
			bytes += int64(len(entry.Line) + entry.MetadataBytes)
		}
		s.meter.ObserveLogs(meter.LogBatch{Labels: labels, Lines: lines, Bytes: bytes})
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleOTLPMetrics(w http.ResponseWriter, r *http.Request) {
	req := pmetricotlp.NewExportRequest()
	if err := s.decodeOTLPRequest(r, req); err != nil {
		writeRequestError(w, err)
		return
	}
	s.meter.ObserveMetrics(metricPoints(req.Metrics(), tenantFromRequest(r)))
	writeOTLPSuccess(w, pmetricotlp.NewExportResponse())
}

func (s *Server) handleOTLPLogs(w http.ResponseWriter, r *http.Request) {
	req := plogotlp.NewExportRequest()
	if err := s.decodeOTLPRequest(r, req); err != nil {
		writeRequestError(w, err)
		return
	}
	for _, batch := range logBatches(req.Logs(), tenantFromRequest(r)) {
		s.meter.ObserveLogs(batch)
	}
	writeOTLPSuccess(w, plogotlp.NewExportResponse())
}

func (s *Server) handleOTLPTraces(w http.ResponseWriter, r *http.Request) {
	req := ptraceotlp.NewExportRequest()
	if err := s.decodeOTLPRequest(r, req); err != nil {
		writeRequestError(w, err)
		return
	}
	td := req.Traces()
	for _, batch := range traceBatches(td, tenantFromRequest(r)) {
		s.meter.ObserveTraces(batch)
	}
	writeOTLPSuccess(w, ptraceotlp.NewExportResponse())
}

func (s *Server) handleReport(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(s.meter.Snapshot())
}

func (s *Server) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	report := s.meter.Snapshot()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	fmt.Fprintf(w, "# HELP telemetry_scale_active_series Active metric series seen in the capture window.\n")
	fmt.Fprintf(w, "# TYPE telemetry_scale_active_series gauge\n")
	fmt.Fprintf(w, "telemetry_scale_active_series %d\n", report.Totals.Metrics.ActiveSeries)
	fmt.Fprintf(w, "# HELP telemetry_scale_samples_total Metric samples received.\n")
	fmt.Fprintf(w, "# TYPE telemetry_scale_samples_total counter\n")
	fmt.Fprintf(w, "telemetry_scale_samples_total %d\n", report.Totals.Metrics.Samples)
	fmt.Fprintf(w, "# HELP telemetry_scale_log_bytes_total Log bytes received.\n")
	fmt.Fprintf(w, "# TYPE telemetry_scale_log_bytes_total counter\n")
	fmt.Fprintf(w, "telemetry_scale_log_bytes_total %d\n", report.Totals.Logs.Bytes)
	fmt.Fprintf(w, "# HELP telemetry_scale_trace_bytes_total Trace bytes received.\n")
	fmt.Fprintf(w, "# TYPE telemetry_scale_trace_bytes_total counter\n")
	fmt.Fprintf(w, "telemetry_scale_trace_bytes_total %d\n", report.Totals.Traces.Bytes)
	fmt.Fprintf(w, "# HELP telemetry_scale_bytes_total Bytes received by signal and source bucket.\n")
	fmt.Fprintf(w, "# TYPE telemetry_scale_bytes_total counter\n")
	for bucket, c := range report.BySource {
		fmt.Fprintf(w, "telemetry_scale_bytes_total{signal=%q,source=%q} %d\n", "logs", bucket, c.Logs.Bytes)
		fmt.Fprintf(w, "telemetry_scale_bytes_total{signal=%q,source=%q} %d\n", "traces", bucket, c.Traces.Bytes)
		fmt.Fprintf(w, "telemetry_scale_active_series{source=%q} %d\n", bucket, c.Metrics.ActiveSeries)
		fmt.Fprintf(w, "telemetry_scale_samples_total{source=%q} %d\n", bucket, c.Metrics.Samples)
	}
}

type otlpRequest interface {
	UnmarshalProto([]byte) error
	UnmarshalJSON([]byte) error
}

type otlpResponse interface {
	MarshalProto() ([]byte, error)
}

func (s *Server) decodeOTLPRequest(r *http.Request, req otlpRequest) error {
	if r.Method != http.MethodPost {
		return errMethodNotAllowed
	}
	body, err := s.readBody(r)
	if err != nil {
		return err
	}
	if strings.Contains(r.Header.Get("Content-Type"), "json") {
		if err := req.UnmarshalJSON(body); err != nil {
			return fmt.Errorf("invalid OTLP JSON body")
		}
		return nil
	}
	if err := req.UnmarshalProto(body); err != nil {
		return fmt.Errorf("invalid OTLP protobuf body (set Content-Type: application/json for JSON)")
	}
	return nil
}

func decodeOTLPRequest(r *http.Request, req otlpRequest) error {
	// Kept for tests that call the helper directly; prefer Server.decodeOTLPRequest.
	s := &Server{maxBodyBytes: 16 << 20}
	return s.decodeOTLPRequest(r, req)
}

func writeOTLPSuccess(w http.ResponseWriter, resp otlpResponse) {
	body, err := resp.MarshalProto()
	if err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

var (
	errMethodNotAllowed = fmt.Errorf("method not allowed: use POST")
	errBodyTooLarge     = fmt.Errorf("request body exceeds configured max_body_bytes")
)

func (s *Server) readBody(r *http.Request) ([]byte, error) {
	r.Body = http.MaxBytesReader(nil, r.Body, s.maxBodyBytes)
	var reader io.Reader = r.Body
	if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(r.Body)
		if err != nil {
			return nil, fmt.Errorf("invalid gzip body: %w", err)
		}
		defer gz.Close()
		// Cap decompressed size independently of compressed wire size.
		reader = io.LimitReader(gz, s.maxBodyBytes+1)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return nil, errBodyTooLarge
		}
		// MaxBytesReader may wrap as generic error containing message.
		if strings.Contains(err.Error(), "http: request body too large") {
			return nil, errBodyTooLarge
		}
		return nil, err
	}
	if int64(len(body)) > s.maxBodyBytes {
		return nil, errBodyTooLarge
	}
	return body, nil
}

func decodeSnappyCapped(src []byte, max int64) ([]byte, error) {
	n, err := snappy.DecodedLen(src)
	if err != nil {
		return nil, err
	}
	if int64(n) > max {
		return nil, errBodyTooLarge
	}
	return snappy.Decode(nil, src)
}

func writeRequestError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errMethodNotAllowed):
		http.Error(w, err.Error(), http.StatusMethodNotAllowed)
	case errors.Is(err, errBodyTooLarge):
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

func readPossiblyGzip(r *http.Request) ([]byte, error) {
	s := &Server{maxBodyBytes: 16 << 20}
	return s.readBody(r)
}

func tenantFromRequest(r *http.Request) string {
	if tenant := r.Header.Get("X-Scope-OrgID"); tenant != "" {
		return tenant
	}
	if user, _, ok := r.BasicAuth(); ok && user != "" {
		return user
	}
	return "anonymous"
}

func decodeRemoteWrite(body []byte, contentType string, tenant string) ([]meter.SeriesPoint, error) {
	if strings.Contains(contentType, "io.prometheus.write.v2.Request") {
		var req writev2.Request
		if err := req.Unmarshal(body); err != nil {
			return nil, fmt.Errorf("invalid remote_write v2 protobuf")
		}
		points := make([]meter.SeriesPoint, 0, len(req.Timeseries))
		for _, ts := range req.Timeseries {
			labels := map[string]string{"tenant": tenant}
			refs := ts.GetLabelsRefs()
			for i := 0; i+1 < len(refs); i += 2 {
				nameIdx := int(refs[i])
				valueIdx := int(refs[i+1])
				if nameIdx >= 0 && nameIdx < len(req.Symbols) && valueIdx >= 0 && valueIdx < len(req.Symbols) {
					labels[req.Symbols[nameIdx]] = req.Symbols[valueIdx]
				}
			}
			points = append(points, meter.SeriesPoint{Labels: labels, Samples: remoteWriteV2SampleCount(ts)})
		}
		return points, nil
	}

	var req prompb.WriteRequest
	if err := req.Unmarshal(body); err != nil {
		return nil, fmt.Errorf("invalid remote_write protobuf")
	}
	points := make([]meter.SeriesPoint, 0, len(req.Timeseries))
	for _, ts := range req.Timeseries {
		labels := map[string]string{"tenant": tenant}
		for _, l := range ts.Labels {
			labels[l.Name] = l.Value
		}
		points = append(points, meter.SeriesPoint{Labels: labels, Samples: remoteWriteV1SampleCount(ts)})
	}
	return points, nil
}

// remoteWriteV1SampleCount counts float samples plus histogram bucket slots.
// Exemplars are intentionally excluded — they are not DPM samples.
func remoteWriteV1SampleCount(ts prompb.TimeSeries) int64 {
	n := int64(len(ts.Samples))
	for _, h := range ts.Histograms {
		n += histogramBucketSlots(len(h.PositiveDeltas)+len(h.NegativeDeltas)+len(h.PositiveCounts)+len(h.NegativeCounts), h.GetZeroCountInt() != 0 || h.GetZeroCountFloat() != 0)
	}
	return n
}

func remoteWriteV2SampleCount(ts writev2.TimeSeries) int64 {
	n := int64(len(ts.Samples))
	for _, h := range ts.Histograms {
		n += histogramBucketSlots(len(h.PositiveDeltas)+len(h.NegativeDeltas)+len(h.PositiveCounts)+len(h.NegativeCounts), h.GetZeroCountInt() != 0 || h.GetZeroCountFloat() != 0)
	}
	return n
}

func histogramBucketSlots(bucketValues int, hasZero bool) int64 {
	n := int64(bucketValues)
	if hasZero {
		n++
	}
	if n < 1 {
		return 1
	}
	return n
}

type metricsGRPC struct {
	pmetricotlp.UnimplementedGRPCServer
	meter *meter.Meter
}

func (s *metricsGRPC) Export(_ context.Context, req pmetricotlp.ExportRequest) (pmetricotlp.ExportResponse, error) {
	s.meter.ObserveMetrics(metricPoints(req.Metrics(), "otlp-grpc"))
	return pmetricotlp.NewExportResponse(), nil
}

type logsGRPC struct {
	plogotlp.UnimplementedGRPCServer
	meter *meter.Meter
}

func (s *logsGRPC) Export(_ context.Context, req plogotlp.ExportRequest) (plogotlp.ExportResponse, error) {
	for _, batch := range logBatches(req.Logs(), "otlp-grpc") {
		s.meter.ObserveLogs(batch)
	}
	return plogotlp.NewExportResponse(), nil
}

type tracesGRPC struct {
	ptraceotlp.UnimplementedGRPCServer
	meter *meter.Meter
}

func (s *tracesGRPC) Export(_ context.Context, req ptraceotlp.ExportRequest) (ptraceotlp.ExportResponse, error) {
	for _, batch := range traceBatches(req.Traces(), "otlp-grpc") {
		s.meter.ObserveTraces(batch)
	}
	return ptraceotlp.NewExportResponse(), nil
}

type lokiJSONPush struct {
	Streams []lokiStream `json:"streams"`
}

type lokiStream struct {
	Stream string      `json:"stream"`
	Values []lokiEntry `json:"values"`
}

func (s *lokiStream) UnmarshalJSON(b []byte) error {
	var raw struct {
		Stream map[string]string `json:"stream"`
		Values [][]any           `json:"values"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	parts := make([]string, 0, len(raw.Stream))
	for k, v := range raw.Stream {
		parts = append(parts, fmt.Sprintf(`%s="%s"`, k, v))
	}
	s.Stream = "{" + strings.Join(parts, ",") + "}"
	for _, value := range raw.Values {
		if len(value) < 2 {
			continue
		}
		line, _ := value[1].(string)
		metadataBytes := 0
		if len(value) > 2 {
			if md, ok := value[2].(map[string]any); ok {
				for k, v := range md {
					metadataBytes += len(k) + len(fmt.Sprint(v))
				}
			}
		}
		s.Values = append(s.Values, lokiEntry{Line: line, MetadataBytes: metadataBytes})
	}
	return nil
}

type lokiEntry struct {
	Line          string
	MetadataBytes int
}

func parseLokiPushProto(b []byte) ([]lokiStream, error) {
	var streams []lokiStream
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		b = b[n:]
		if num == 1 && typ == protowire.BytesType {
			value, n := protowire.ConsumeBytes(b)
			if n < 0 {
				return nil, protowire.ParseError(n)
			}
			stream, err := parseLokiStreamProto(value)
			if err != nil {
				return nil, err
			}
			streams = append(streams, stream)
			b = b[n:]
			continue
		}
		n = protowire.ConsumeFieldValue(num, typ, b)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		b = b[n:]
	}
	return streams, nil
}

func parseLokiStreamProto(b []byte) (lokiStream, error) {
	var stream lokiStream
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return stream, protowire.ParseError(n)
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			value, n := protowire.ConsumeString(b)
			if n < 0 {
				return stream, protowire.ParseError(n)
			}
			stream.Stream = value
			b = b[n:]
		case num == 2 && typ == protowire.BytesType:
			value, n := protowire.ConsumeBytes(b)
			if n < 0 {
				return stream, protowire.ParseError(n)
			}
			entry, err := parseLokiEntryProto(value)
			if err != nil {
				return stream, err
			}
			stream.Values = append(stream.Values, entry)
			b = b[n:]
		default:
			n = protowire.ConsumeFieldValue(num, typ, b)
			if n < 0 {
				return stream, protowire.ParseError(n)
			}
			b = b[n:]
		}
	}
	return stream, nil
}

func parseLokiEntryProto(b []byte) (lokiEntry, error) {
	var entry lokiEntry
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return entry, protowire.ParseError(n)
		}
		b = b[n:]
		switch {
		case num == 2 && typ == protowire.BytesType:
			value, n := protowire.ConsumeString(b)
			if n < 0 {
				return entry, protowire.ParseError(n)
			}
			entry.Line = value
			b = b[n:]
		case num == 3 && typ == protowire.BytesType:
			value, n := protowire.ConsumeBytes(b)
			if n < 0 {
				return entry, protowire.ParseError(n)
			}
			entry.MetadataBytes += parseLokiLabelPairBytes(value)
			b = b[n:]
		default:
			n = protowire.ConsumeFieldValue(num, typ, b)
			if n < 0 {
				return entry, protowire.ParseError(n)
			}
			b = b[n:]
		}
	}
	return entry, nil
}

func parseLokiLabelPairBytes(b []byte) int {
	total := 0
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return total
		}
		b = b[n:]
		if (num == 1 || num == 2) && typ == protowire.BytesType {
			value, n := protowire.ConsumeString(b)
			if n < 0 {
				return total
			}
			total += len(value)
			b = b[n:]
			continue
		}
		n = protowire.ConsumeFieldValue(num, typ, b)
		if n < 0 {
			return total
		}
		b = b[n:]
	}
	return total
}

func metricPoints(md pmetric.Metrics, tenant string) []meter.SeriesPoint {
	var points []meter.SeriesPoint
	for i := 0; i < md.ResourceMetrics().Len(); i++ {
		rm := md.ResourceMetrics().At(i)
		resource := attrsToMap(rm.Resource().Attributes())
		resource["tenant"] = tenant
		promoteResourceLabels(resource)
		if hasNonIdentityResourceAttrs(resource) {
			target := cloneMap(resource)
			target["__name__"] = "target_info"
			points = append(points, meter.SeriesPoint{Labels: target, Samples: 1})
		}
		for j := 0; j < rm.ScopeMetrics().Len(); j++ {
			sm := rm.ScopeMetrics().At(j)
			for k := 0; k < sm.Metrics().Len(); k++ {
				metric := sm.Metrics().At(k)
				labels := cloneMap(resource)
				labels["__name__"] = prometheusMetricName(metric)
				appendMetricPoints(&points, labels, metric)
			}
		}
	}
	return points
}

func promoteResourceLabels(resource map[string]string) {
	if resource["service.name"] != "" && resource["job"] == "" {
		resource["job"] = resource["service.name"]
	}
	if resource["service_name"] != "" && resource["job"] == "" {
		resource["job"] = resource["service_name"]
	}
	if resource["service.instance.id"] != "" && resource["instance"] == "" {
		resource["instance"] = resource["service.instance.id"]
	}
	if resource["k8s.namespace.name"] != "" && resource["namespace"] == "" {
		resource["namespace"] = resource["k8s.namespace.name"]
	}
}

func hasNonIdentityResourceAttrs(resource map[string]string) bool {
	for k := range resource {
		switch k {
		case "tenant", "__name__":
			continue
		default:
			return true
		}
	}
	return false
}

func prometheusMetricName(metric pmetric.Metric) string {
	name := sanitizeMetricName(metric.Name())
	unit := sanitizeMetricName(metric.Unit())
	switch metric.Type() {
	case pmetric.MetricTypeSum:
		if metric.Sum().IsMonotonic() && !strings.HasSuffix(name, "_total") && !strings.HasSuffix(name, "_sum") {
			name += "_total"
		}
	}
	if unit != "" && unit != "1" && !strings.HasSuffix(name, "_"+unit) {
		// Keep lightweight: append only simple unit tokens already sanitized.
		switch unit {
		case "s", "ms", "us", "ns", "By", "bytes":
			if unit == "By" || unit == "bytes" {
				unit = "bytes"
			}
			name += "_" + unit
		}
	}
	return name
}

func appendMetricPoints(points *[]meter.SeriesPoint, base map[string]string, metric pmetric.Metric) {
	switch metric.Type() {
	case pmetric.MetricTypeGauge:
		dps := metric.Gauge().DataPoints()
		for i := 0; i < dps.Len(); i++ {
			*points = append(*points, meter.SeriesPoint{Labels: mergeAttrs(base, dps.At(i).Attributes()), Samples: 1})
		}
	case pmetric.MetricTypeSum:
		dps := metric.Sum().DataPoints()
		for i := 0; i < dps.Len(); i++ {
			*points = append(*points, meter.SeriesPoint{Labels: mergeAttrs(base, dps.At(i).Attributes()), Samples: 1})
		}
	case pmetric.MetricTypeHistogram:
		dps := metric.Histogram().DataPoints()
		for i := 0; i < dps.Len(); i++ {
			labels := mergeAttrs(base, dps.At(i).Attributes())
			*points = append(*points, meter.SeriesPoint{Labels: labels, Samples: int64(max(1, dps.At(i).BucketCounts().Len()))})
		}
	case pmetric.MetricTypeExponentialHistogram:
		dps := metric.ExponentialHistogram().DataPoints()
		for i := 0; i < dps.Len(); i++ {
			labels := mergeAttrs(base, dps.At(i).Attributes())
			buckets := dps.At(i).Positive().BucketCounts().Len() + dps.At(i).Negative().BucketCounts().Len()
			*points = append(*points, meter.SeriesPoint{Labels: labels, Samples: int64(max(1, buckets))})
		}
	case pmetric.MetricTypeSummary:
		dps := metric.Summary().DataPoints()
		for i := 0; i < dps.Len(); i++ {
			*points = append(*points, meter.SeriesPoint{Labels: mergeAttrs(base, dps.At(i).Attributes()), Samples: int64(max(1, dps.At(i).QuantileValues().Len()))})
		}
	}
}

func logBatches(ld plog.Logs, tenant string) []meter.LogBatch {
	var batches []meter.LogBatch
	for i := 0; i < ld.ResourceLogs().Len(); i++ {
		rl := ld.ResourceLogs().At(i)
		attrs := attrsToMap(rl.Resource().Attributes())
		attrs["tenant"] = tenant
		for j := 0; j < rl.ScopeLogs().Len(); j++ {
			sl := rl.ScopeLogs().At(j)
			var lines, bytes int64
			for k := 0; k < sl.LogRecords().Len(); k++ {
				rec := sl.LogRecords().At(k)
				lines++
				bytes += int64(len(rec.Body().AsString()) + attrsBytes(rec.Attributes()))
			}
			batches = append(batches, meter.LogBatch{Labels: cloneMap(attrs), Lines: lines, Bytes: bytes})
		}
	}
	return batches
}

func traceBatches(td ptrace.Traces, tenant string) []meter.TraceBatch {
	totalSize := (&ptrace.ProtoMarshaler{}).TracesSize(td)
	totalSpans := td.SpanCount()
	if totalSpans == 0 {
		return nil
	}

	var batches []meter.TraceBatch
	for i := 0; i < td.ResourceSpans().Len(); i++ {
		rs := td.ResourceSpans().At(i)
		attrs := attrsToMap(rs.Resource().Attributes())
		attrs["tenant"] = tenant
		spans := 0
		for j := 0; j < rs.ScopeSpans().Len(); j++ {
			spans += rs.ScopeSpans().At(j).Spans().Len()
		}
		bytes := int64(0)
		if spans > 0 {
			bytes = int64(float64(totalSize) * (float64(spans) / float64(totalSpans)))
		}
		batches = append(batches, meter.TraceBatch{Attrs: attrs, Spans: int64(spans), Bytes: bytes})
	}
	return batches
}

func attrsToMap(attrs pcommon.Map) map[string]string {
	out := map[string]string{}
	attrs.Range(func(k string, v pcommon.Value) bool {
		out[k] = v.AsString()
		return true
	})
	return out
}

func mergeAttrs(base map[string]string, attrs pcommon.Map) map[string]string {
	out := cloneMap(base)
	attrs.Range(func(k string, v pcommon.Value) bool {
		out[k] = v.AsString()
		return true
	})
	return out
}

func cloneMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func attrsBytes(attrs pcommon.Map) int {
	n := 0
	attrs.Range(func(k string, v pcommon.Value) bool {
		n += len(k) + len(v.AsString())
		return true
	})
	return n
}

func sanitizeMetricName(name string) string {
	replacer := strings.NewReplacer(".", "_", "-", "_", "/", "_")
	return replacer.Replace(name)
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func Shutdown(ctx context.Context, srv *http.Server) error {
	return srv.Shutdown(ctx)
}
