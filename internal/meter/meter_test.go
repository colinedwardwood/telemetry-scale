package meter

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMetricsSourceBucketsAndFacet(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Facet.Enabled = true
	cfg.Facet.Label = "namespace"
	m := New(cfg)

	m.ObserveMetrics([]SeriesPoint{
		{Labels: map[string]string{"__name__": "node_cpu_seconds_total", "job": "node-exporter", "namespace": "monitoring"}, Samples: 2},
		{Labels: map[string]string{"__name__": "http_requests_total", "service.name": "checkout", "k8s.namespace.name": "shop"}, Samples: 3},
	})

	report := m.Snapshot()
	if report.Totals.ActiveSeries != 2 {
		t.Fatalf("active series = %d, want 2", report.Totals.ActiveSeries)
	}
	if got := report.BySource["node_infra"].Samples; got != 2 {
		t.Fatalf("node_infra samples = %d, want 2", got)
	}
	if got := report.BySource["apps"].Samples; got != 3 {
		t.Fatalf("apps samples = %d, want 3", got)
	}
	if got := report.ByFacet["shop"].Samples; got != 3 {
		t.Fatalf("shop facet samples = %d, want 3", got)
	}
}

func TestHADedupStripsReplica(t *testing.T) {
	cfg := DefaultConfig()
	cfg.EnableHADedup = true
	m := New(cfg)

	labelsA := map[string]string{"__name__": "up", "job": "app", "cluster": "prod", "__replica__": "a"}
	labelsB := map[string]string{"__name__": "up", "job": "app", "cluster": "prod", "__replica__": "b"}

	m.ObserveMetrics([]SeriesPoint{{Labels: labelsA, Samples: 1}})
	m.ObserveMetrics([]SeriesPoint{{Labels: labelsB, Samples: 1}})

	report := m.Snapshot()
	if report.Totals.ActiveSeries != 1 {
		t.Fatalf("active series = %d, want 1 after HA dedup", report.Totals.ActiveSeries)
	}
	if report.Totals.Samples != 1 {
		t.Fatalf("samples = %d, want 1 after non-leader replica drop", report.Totals.Samples)
	}
}

func TestLogsAndTracesAccumulateBytes(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Facet.Enabled = true
	cfg.Facet.Label = "namespace"
	m := New(cfg)

	m.ObserveLogs(LogBatch{
		Labels: map[string]string{"job": "node-exporter", "namespace": "monitoring"},
		Lines:  2,
		Bytes:  100,
	})
	m.ObserveTraces(TraceBatch{
		Attrs: map[string]string{"service.name": "checkout", "k8s.namespace.name": "shop"},
		Spans: 3,
		Bytes: 250,
	})

	report := m.Snapshot()
	if report.Totals.Lines != 2 {
		t.Fatalf("lines = %d, want 2", report.Totals.Lines)
	}
	if report.Totals.Spans != 3 {
		t.Fatalf("spans = %d, want 3", report.Totals.Spans)
	}
	if report.Totals.Bytes != 350 {
		t.Fatalf("bytes = %d, want 350 (logs+traces blended today)", report.Totals.Bytes)
	}
	if report.BySource["node_infra"].Bytes != 100 {
		t.Fatalf("node_infra bytes = %d, want 100", report.BySource["node_infra"].Bytes)
	}
	if report.BySource["apps"].Bytes != 250 {
		t.Fatalf("apps bytes = %d, want 250", report.BySource["apps"].Bytes)
	}
	if report.Totals.ProjectedGBMonth <= 0 {
		t.Fatal("expected projected_gb_month > 0")
	}
}

func TestIntegrationsAndUnclassifiedBuckets(t *testing.T) {
	m := New(DefaultConfig())
	m.ObserveMetrics([]SeriesPoint{
		{Labels: map[string]string{"__name__": "up", "job": "integrations/mysql"}, Samples: 1},
		{Labels: map[string]string{"__name__": "custom_metric"}, Samples: 1},
	})
	report := m.Snapshot()
	if report.BySource["integrations"].Samples != 1 {
		t.Fatalf("integrations samples = %d, want 1", report.BySource["integrations"].Samples)
	}
	if report.BySource["unclassified"].Samples != 1 {
		t.Fatalf("unclassified samples = %d, want 1", report.BySource["unclassified"].Samples)
	}
}

func TestFacetOverflowUsesOther(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Facet.Enabled = true
	cfg.Facet.Label = "namespace"
	cfg.Facet.TopN = 1
	m := New(cfg)

	m.ObserveLogs(LogBatch{Labels: map[string]string{"namespace": "a", "job": "app"}, Lines: 1, Bytes: 10})
	m.ObserveLogs(LogBatch{Labels: map[string]string{"namespace": "b", "job": "app"}, Lines: 1, Bytes: 20})

	report := m.Snapshot()
	if _, ok := report.ByFacet["a"]; !ok {
		t.Fatal("expected facet a")
	}
	if report.ByFacet["__other__"].Bytes != 20 {
		t.Fatalf("__other__ bytes = %d, want 20", report.ByFacet["__other__"].Bytes)
	}
}

func TestActiveSeriesPurge(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ActiveSeriesWindow = 10 * time.Millisecond
	m := New(cfg)

	m.ObserveMetrics([]SeriesPoint{{Labels: map[string]string{"__name__": "up", "job": "app"}, Samples: 1}})
	if m.Snapshot().Totals.ActiveSeries != 1 {
		t.Fatal("expected 1 active series")
	}
	time.Sleep(25 * time.Millisecond)
	if got := m.Snapshot().Totals.ActiveSeries; got != 0 {
		t.Fatalf("active series after idle = %d, want 0", got)
	}
}

func TestLabelsFromString(t *testing.T) {
	got := LabelsFromString(`{job="node-exporter", namespace="monitoring"}`)
	if got["job"] != "node-exporter" || got["namespace"] != "monitoring" {
		t.Fatalf("unexpected labels: %#v", got)
	}
}

func TestLoadConfigFromFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := []byte("listen: \":9999\"\ngrpc_listen: \":9998\"\nenable_ha_dedup: false\n")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":9999" || cfg.GRPCListen != ":9998" || cfg.EnableHADedup {
		t.Fatalf("unexpected config: %#v", cfg)
	}
}

func TestLoadConfigRejectsBadRegex(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.yaml")
	content := []byte("buckets:\n  - name: bad\n    matchers:\n      - label: job\n        regex: \"([\"\n")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("expected regex compile error")
	}
}

func TestReportProjectionMath(t *testing.T) {
	c := Counters{Samples: 60, Bytes: 1_000_000_000}
	out := enrichCounters(c, time.Minute)
	if out.SamplesPerSecond != 1 {
		t.Fatalf("samples/s = %v, want 1", out.SamplesPerSecond)
	}
	if out.ProjectedDPM != 60 {
		t.Fatalf("dpm = %v, want 60", out.ProjectedDPM)
	}
	// 1 GB in 60s → ~1 GB/s * secondsPerMonth
	wantGB := (1_000_000_000.0 / 60.0 * secondsPerMonth) / 1_000_000_000
	if out.ProjectedGBMonth < wantGB*0.99 || out.ProjectedGBMonth > wantGB*1.01 {
		t.Fatalf("projected_gb_month = %v, want ~%v", out.ProjectedGBMonth, wantGB)
	}
}
