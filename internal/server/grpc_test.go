package server

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/colin/telemetry-scale/internal/meter"
	"github.com/colin/telemetry-scale/internal/prompb"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func startTestGRPC(t *testing.T, dialOpts ...grpc.DialOption) (*meter.Meter, *grpc.ClientConn, context.Context) {
	t.Helper()
	m := mustMeter(t)
	gs := New(m).GRPCServer()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		gs.GracefulStop()
		_ = lis.Close()
	})
	go func() { _ = gs.Serve(lis) }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)

	opts := append([]grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithBlock(),
	}, dialOpts...)
	conn, err := grpc.DialContext(ctx, lis.Addr().String(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return m, conn, ctx
}

func TestOTLPGRPCExportSmoke(t *testing.T) {
	m, conn, ctx := startTestGRPC(t)

	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	rm.Resource().Attributes().PutStr("service.name", "checkout")
	metric := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	metric.SetName("http.requests")
	metric.SetEmptyGauge().DataPoints().AppendEmpty().SetDoubleValue(1)
	if _, err := pmetricotlp.NewGRPCClient(conn).Export(ctx, pmetricotlp.NewExportRequestFromMetrics(md)); err != nil {
		t.Fatalf("metrics export: %v", err)
	}

	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr("service.name", "checkout")
	rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Body().SetStr("hello")
	if _, err := plogotlp.NewGRPCClient(conn).Export(ctx, plogotlp.NewExportRequestFromLogs(ld)); err != nil {
		t.Fatalf("logs export: %v", err)
	}

	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", "checkout")
	span := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetName("GET /")
	span.SetTraceID(pcommon.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	span.SetSpanID(pcommon.SpanID{1, 2, 3, 4, 5, 6, 7, 8})
	if _, err := ptraceotlp.NewGRPCClient(conn).Export(ctx, ptraceotlp.NewExportRequestFromTraces(td)); err != nil {
		t.Fatalf("traces export: %v", err)
	}

	report := m.Snapshot()
	if report.Totals.Metrics.ActiveSeries < 1 || report.Totals.Logs.Lines < 1 || report.Totals.Traces.Spans < 1 {
		t.Fatalf("expected gRPC ingest, got %#v", report.Totals)
	}
}

func TestOTLPGRPCExportGzip(t *testing.T) {
	m, conn, ctx := startTestGRPC(t, grpc.WithDefaultCallOptions(grpc.UseCompressor("gzip")))

	td := ptrace.NewTraces()
	rs := td.ResourceSpans().AppendEmpty()
	rs.Resource().Attributes().PutStr("service.name", "morra-game")
	rs.Resource().Attributes().PutStr("k8s.namespace.name", "morra")
	span := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetName("PlayRound")
	span.SetTraceID(pcommon.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	span.SetSpanID(pcommon.SpanID{1, 2, 3, 4, 5, 6, 7, 8})
	if _, err := ptraceotlp.NewGRPCClient(conn).Export(ctx, ptraceotlp.NewExportRequestFromTraces(td)); err != nil {
		t.Fatalf("gzip traces export: %v", err)
	}
	if got := m.Snapshot().Totals.Traces.Spans; got < 1 {
		t.Fatalf("expected gzip-compressed spans, got %d", got)
	}
}

func TestRemoteWriteSampleCountIgnoresExemplarsUsesHistogramBuckets(t *testing.T) {
	ts := prompb.TimeSeries{
		Samples:   []prompb.Sample{{Value: 1}, {Value: 2}},
		Exemplars: []prompb.Exemplar{{Value: 9}, {Value: 8}, {Value: 7}},
		Histograms: []prompb.Histogram{{
			PositiveDeltas: []int64{1, 2, 3},
			ZeroCount:      &prompb.Histogram_ZeroCountInt{ZeroCountInt: 1},
		}},
	}
	if got := remoteWriteV1SampleCount(ts); got != 6 {
		t.Fatalf("sample count = %d, want 6", got)
	}
	emptyHist := prompb.TimeSeries{Histograms: []prompb.Histogram{{}}}
	if got := remoteWriteV1SampleCount(emptyHist); got != 1 {
		t.Fatalf("empty histogram sample count = %d, want 1", got)
	}
}
