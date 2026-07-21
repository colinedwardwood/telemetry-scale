package server

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/colin/telemetry-scale/internal/meter"
	"github.com/golang/snappy"
	"github.com/prometheus/prometheus/prompb"
	writev2 "github.com/prometheus/prometheus/prompb/io/prometheus/write/v2"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"google.golang.org/protobuf/encoding/protowire"
)

func TestRejectOversizedBody(t *testing.T) {
	m := meter.New(meter.DefaultConfig())
	s := NewWithLimits(m, 64)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	resp, err := http.Post(ts.URL+"/loki/api/v1/push", "application/json", strings.NewReader(strings.Repeat("x", 1024)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d body = %s", resp.StatusCode, b)
	}
}

func TestRejectGzipBombPastLimit(t *testing.T) {
	m := meter.New(meter.DefaultConfig())
	s := NewWithLimits(m, 256)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write([]byte(strings.Repeat("A", 4096))); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if buf.Len() >= 256 {
		t.Fatalf("gzip payload unexpectedly large: %d", buf.Len())
	}

	req, err := http.NewRequest(http.MethodPost, ts.URL+"/loki/api/v1/push", bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d body = %s", resp.StatusCode, b)
	}
}

func TestRejectSnappyDecodedPastLimit(t *testing.T) {
	m := meter.New(meter.DefaultConfig())
	s := NewWithLimits(m, 64)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	raw := []byte(strings.Repeat("B", 1024))
	body := snappy.Encode(nil, raw)
	resp, err := http.Post(ts.URL+"/api/prom/push", "application/x-protobuf", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d body = %s", resp.StatusCode, b)
	}
}

func TestRejectMalformedRemoteWrite(t *testing.T) {
	s := New(meter.New(meter.DefaultConfig()))
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	resp, err := http.Post(ts.URL+"/api/prom/push", "application/x-protobuf", strings.NewReader("not-snappy"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	b, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(b), "snappy") {
		t.Fatalf("expected snappy guidance, got %q", b)
	}
}

func TestOTLPPromSeriesIdentity(t *testing.T) {
	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	rm.Resource().Attributes().PutStr("service.name", "checkout")
	rm.Resource().Attributes().PutStr("service.instance.id", "pod-1")
	rm.Resource().Attributes().PutStr("k8s.namespace.name", "shop")
	metric := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	metric.SetName("http.server.duration")
	metric.SetUnit("ms")
	sum := metric.SetEmptySum()
	sum.SetIsMonotonic(true)
	sum.DataPoints().AppendEmpty().SetDoubleValue(1)

	points := metricPoints(md, "tenant-a")
	var sawTarget, sawMetric bool
	for _, p := range points {
		switch p.Labels["__name__"] {
		case "target_info":
			sawTarget = true
			if p.Labels["job"] != "checkout" || p.Labels["instance"] != "pod-1" || p.Labels["namespace"] != "shop" {
				t.Fatalf("target_info labels = %#v", p.Labels)
			}
		case "http_server_duration_total_ms":
			sawMetric = true
			if p.Labels["job"] != "checkout" {
				t.Fatalf("metric job = %q", p.Labels["job"])
			}
		}
	}
	if !sawTarget || !sawMetric {
		t.Fatalf("expected target_info and renamed metric series, got %#v", points)
	}
}

func TestReadyAndReport(t *testing.T) {
	s := New(meter.New(meter.DefaultConfig()))
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	resp, err := http.Get(ts.URL + "/ready")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("ready status = %d", resp.StatusCode)
	}

	resp, err = http.Get(ts.URL + "/report")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("report status = %d", resp.StatusCode)
	}
	var report meter.Report
	if err := json.NewDecoder(resp.Body).Decode(&report); err != nil {
		t.Fatal(err)
	}
	if len(report.Notes) == 0 {
		t.Fatal("expected report notes")
	}
}

func TestRemoteWriteV2(t *testing.T) {
	m := meter.New(meter.DefaultConfig())
	s := New(m)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	req := &writev2.Request{
		Symbols: []string{"", "__name__", "up", "job", "node-exporter"},
		Timeseries: []writev2.TimeSeries{{
			LabelsRefs: []uint32{1, 2, 3, 4},
			Samples:    []writev2.Sample{{Value: 1, Timestamp: 1}},
		}},
	}
	raw, err := req.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	body := snappy.Encode(nil, raw)
	httpReq, err := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/write", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	httpReq.Header.Set("Content-Type", "application/x-protobuf;proto=io.prometheus.write.v2.Request")
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d body = %s", resp.StatusCode, b)
	}
	report := m.Snapshot()
	if report.Totals.Metrics.ActiveSeries != 1 || report.Totals.Metrics.Samples != 1 {
		t.Fatalf("unexpected RW2 totals: %#v", report.Totals.Metrics)
	}
	if report.BySource["node_infra"].Metrics.Samples != 1 {
		t.Fatalf("expected node_infra from RW2 labels, got %#v", report.BySource)
	}
}

func TestOTLPJSONMetricsLogsTraces(t *testing.T) {
	m := meter.New(meter.DefaultConfig())
	s := New(m)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	rm.Resource().Attributes().PutStr("service.name", "checkout")
	metric := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	metric.SetName("http.requests")
	metric.SetEmptyGauge().DataPoints().AppendEmpty().SetDoubleValue(1)
	metricsJSON, err := pmetricotlp.NewExportRequestFromMetrics(md).MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	postJSON(t, ts.URL+"/v1/metrics", metricsJSON)

	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr("job", "integrations/mysql")
	rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Body().SetStr("json-log")
	logsJSON, err := plogotlp.NewExportRequestFromLogs(ld).MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	postJSON(t, ts.URL+"/v1/logs", logsJSON)

	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", "checkout")
	span := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetName("GET /")
	span.SetTraceID(pcommon.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	span.SetSpanID(pcommon.SpanID{1, 2, 3, 4, 5, 6, 7, 8})
	tracesJSON, err := ptraceotlp.NewExportRequestFromTraces(td).MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	postJSON(t, ts.URL+"/v1/traces", tracesJSON)

	report := m.Snapshot()
	if report.Totals.Metrics.ActiveSeries < 1 || report.Totals.Logs.Lines < 1 || report.Totals.Traces.Spans < 1 {
		t.Fatalf("expected OTLP JSON ingest, got %#v", report.Totals)
	}
}

func TestRemoteWriteV1(t *testing.T) {
	m := meter.New(meter.DefaultConfig())
	s := New(m)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	req := &prompb.WriteRequest{
		Timeseries: []prompb.TimeSeries{{
			Labels: []prompb.Label{
				{Name: "__name__", Value: "up"},
				{Name: "job", Value: "node-exporter"},
			},
			Samples: []prompb.Sample{{Value: 1, Timestamp: 1}},
		}},
	}
	raw, err := req.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	body := snappy.Encode(nil, raw)
	resp, err := http.Post(ts.URL+"/api/prom/push", "application/x-protobuf", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d body = %s", resp.StatusCode, b)
	}
	report := m.Snapshot()
	if report.Totals.Metrics.ActiveSeries != 1 || report.Totals.Metrics.Samples != 1 {
		t.Fatalf("unexpected metrics totals: series=%d samples=%d", report.Totals.Metrics.ActiveSeries, report.Totals.Metrics.Samples)
	}
	if report.BySource["node_infra"].Metrics.Samples != 1 {
		t.Fatalf("expected node_infra sample, got %#v", report.BySource)
	}
}

func TestLokiJSONPush(t *testing.T) {
	m := meter.New(meter.DefaultConfig())
	s := New(m)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	payload := `{"streams":[{"stream":{"job":"node-exporter","namespace":"monitoring"},"values":[["1","hello world"]]}]}`
	resp, err := http.Post(ts.URL+"/loki/api/v1/push", "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d body = %s", resp.StatusCode, b)
	}
	report := m.Snapshot()
	if report.Totals.Logs.Lines != 1 {
		t.Fatalf("lines = %d, want 1", report.Totals.Logs.Lines)
	}
	if report.Totals.Logs.Bytes != int64(len("hello world")) {
		t.Fatalf("bytes = %d, want %d", report.Totals.Logs.Bytes, len("hello world"))
	}
}

func TestLokiProtobufPush(t *testing.T) {
	m := meter.New(meter.DefaultConfig())
	s := New(m)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	raw := encodeLokiPushProto(`{job="integrations/mysql"}`, "line-one")
	body := snappy.Encode(nil, raw)
	resp, err := http.Post(ts.URL+"/loki/api/v1/push", "application/x-protobuf", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d body = %s", resp.StatusCode, b)
	}
	report := m.Snapshot()
	if report.BySource["integrations"].Logs.Lines != 1 {
		t.Fatalf("expected integrations line, got %#v", report.BySource)
	}
}

func TestOTLPMetricsLogsTraces(t *testing.T) {
	m := meter.New(meter.DefaultConfig())
	s := New(m)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	// metrics
	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	rm.Resource().Attributes().PutStr("service.name", "checkout")
	rm.Resource().Attributes().PutStr("k8s.namespace.name", "shop")
	metric := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	metric.SetName("http.requests")
	metric.SetEmptyGauge().DataPoints().AppendEmpty().SetDoubleValue(1)
	metricsReq := pmetricotlp.NewExportRequestFromMetrics(md)
	metricsBody, err := metricsReq.MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	postProto(t, ts.URL+"/otlp/v1/metrics", metricsBody)

	// logs
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr("service.name", "checkout")
	rec := rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	rec.Body().SetStr("app log")
	logsReq := plogotlp.NewExportRequestFromLogs(ld)
	logsBody, err := logsReq.MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	postProto(t, ts.URL+"/otlp/v1/logs", logsBody)

	// traces
	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", "checkout")
	span := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetName("GET /")
	span.SetTraceID(pcommon.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	span.SetSpanID(pcommon.SpanID{1, 2, 3, 4, 5, 6, 7, 8})
	tracesReq := ptraceotlp.NewExportRequestFromTraces(td)
	tracesBody, err := tracesReq.MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	postProto(t, ts.URL+"/otlp/v1/traces", tracesBody)

	report := m.Snapshot()
	if report.Totals.Metrics.ActiveSeries < 1 {
		t.Fatalf("expected metrics series, got %d", report.Totals.Metrics.ActiveSeries)
	}
	if report.Totals.Logs.Lines < 1 {
		t.Fatalf("expected log lines, got %d", report.Totals.Logs.Lines)
	}
	if report.Totals.Traces.Spans < 1 {
		t.Fatalf("expected spans, got %d", report.Totals.Traces.Spans)
	}
	apps := report.BySource["apps"]
	if apps.Metrics.ActiveSeries < 1 && apps.Logs.Lines < 1 && apps.Traces.Spans < 1 {
		t.Fatalf("expected apps attribution, got %#v", apps)
	}
}

func TestGzipLokiJSON(t *testing.T) {
	m := meter.New(meter.DefaultConfig())
	s := New(m)
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	_, _ = gz.Write([]byte(`{"streams":[{"stream":{"job":"app","service":"api"},"values":[["1","gzipped"]]}]}`))
	_ = gz.Close()

	req, err := http.NewRequest(http.MethodPost, ts.URL+"/loki/api/v1/push", &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d body = %s", resp.StatusCode, b)
	}
	if m.Snapshot().Totals.Logs.Lines != 1 {
		t.Fatal("expected one gzipped log line")
	}
}

func TestMethodNotAllowed(t *testing.T) {
	s := New(meter.New(meter.DefaultConfig()))
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	resp, err := http.Get(ts.URL + "/api/prom/push")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func postProto(t *testing.T, url string, body []byte) {
	t.Helper()
	resp, err := http.Post(url, "application/x-protobuf", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s status = %d body = %s", url, resp.StatusCode, b)
	}
}

func postJSON(t *testing.T, url string, body []byte) {
	t.Helper()
	resp, err := http.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s status = %d body = %s", url, resp.StatusCode, b)
	}
}

func encodeLokiPushProto(labels, line string) []byte {
	// PushRequest { repeated Stream streams = 1 }
	// Stream { string labels = 1; repeated Entry entries = 2 }
	// Entry { string line = 2 }
	var entry []byte
	entry = protowire.AppendTag(entry, 2, protowire.BytesType)
	entry = protowire.AppendString(entry, line)

	var stream []byte
	stream = protowire.AppendTag(stream, 1, protowire.BytesType)
	stream = protowire.AppendString(stream, labels)
	stream = protowire.AppendTag(stream, 2, protowire.BytesType)
	stream = protowire.AppendBytes(stream, entry)

	var req []byte
	req = protowire.AppendTag(req, 1, protowire.BytesType)
	req = protowire.AppendBytes(req, stream)
	return req
}
