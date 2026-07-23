package meter

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func mustNew(t *testing.T, cfg Config) *Meter {
	t.Helper()
	m, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestExpandedDefaultMatchers(t *testing.T) {
	cases := []struct {
		labels map[string]string
		want   string
	}{
		{map[string]string{"job": "kube-state-metrics"}, "k8s_control"},
		{map[string]string{"job": "coredns"}, "k8s_control"},
		{map[string]string{"__name__": "kube_pod_info"}, "k8s_control"},
		{map[string]string{"job": "integrations/postgres"}, "integrations"},
		{map[string]string{"job": "alloy"}, "integrations"},
		{map[string]string{"app.kubernetes.io/name": "checkout"}, "apps"},
		{map[string]string{"__name__": "container_memory_working_set_bytes", "job": "cadvisor"}, "node_infra"},
	}
	for _, tc := range cases {
		m := mustNew(t, DefaultConfig())
		m.ObserveMetrics([]SeriesPoint{{Labels: tc.labels, Samples: 1}})
		report := m.Snapshot()
		if report.BySource[tc.want].Metrics.Samples != 1 {
			t.Fatalf("labels %#v: want bucket %s samples=1, got %#v", tc.labels, tc.want, report.BySource)
		}
	}
}

func TestMetricsSourceBucketsAndFacet(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Facet.Enabled = true
	cfg.Facet.Label = "namespace"
	m := mustNew(t, cfg)

	m.ObserveMetrics([]SeriesPoint{
		{Labels: map[string]string{"__name__": "node_cpu_seconds_total", "job": "node-exporter", "namespace": "monitoring"}, Samples: 2},
		{Labels: map[string]string{"__name__": "http_requests_total", "service.name": "checkout", "k8s.namespace.name": "shop"}, Samples: 3},
	})

	report := m.Snapshot()
	if report.Totals.Metrics.ActiveSeries != 2 {
		t.Fatalf("active series = %d, want 2", report.Totals.Metrics.ActiveSeries)
	}
	if got := report.BySource["node_infra"].Metrics.Samples; got != 2 {
		t.Fatalf("node_infra samples = %d, want 2", got)
	}
	if got := report.BySource["apps"].Metrics.Samples; got != 3 {
		t.Fatalf("apps samples = %d, want 3", got)
	}
	if got := report.ByFacet["shop"].Metrics.Samples; got != 3 {
		t.Fatalf("shop facet samples = %d, want 3", got)
	}
}

func TestHADedupStripsReplica(t *testing.T) {
	cfg := DefaultConfig()
	cfg.EnableHADedup = true
	m := mustNew(t, cfg)

	labelsA := map[string]string{"__name__": "up", "job": "app", "cluster": "prod", "__replica__": "a"}
	labelsB := map[string]string{"__name__": "up", "job": "app", "cluster": "prod", "__replica__": "b"}

	m.ObserveMetrics([]SeriesPoint{{Labels: labelsA, Samples: 1}})
	m.ObserveMetrics([]SeriesPoint{{Labels: labelsB, Samples: 1}})

	report := m.Snapshot()
	if report.Totals.Metrics.ActiveSeries != 1 {
		t.Fatalf("active series = %d, want 1 after HA dedup", report.Totals.Metrics.ActiveSeries)
	}
	if report.Totals.Metrics.Samples != 1 {
		t.Fatalf("samples = %d, want 1 after non-leader replica drop", report.Totals.Metrics.Samples)
	}
}

func TestHALeadersExpireWithWindow(t *testing.T) {
	cfg := DefaultConfig()
	cfg.EnableHADedup = true
	cfg.ActiveSeriesWindow = 20 * time.Millisecond
	m := mustNew(t, cfg)

	m.ObserveMetrics([]SeriesPoint{{
		Labels:  map[string]string{"__name__": "up", "job": "app", "cluster": "prod", "__replica__": "a", "tenant": "t1"},
		Samples: 1,
	}})
	m.mu.Lock()
	if len(m.haLeaders) != 1 {
		m.mu.Unlock()
		t.Fatalf("haLeaders = %d, want 1", len(m.haLeaders))
	}
	m.mu.Unlock()

	ageSeriesAndLeaders(t, m, time.Hour)
	m.Purge()

	m.mu.Lock()
	n := len(m.haLeaders)
	m.mu.Unlock()
	if n != 0 {
		t.Fatalf("haLeaders after window = %d, want 0", n)
	}

	// After expiry, a different replica can become leader.
	m.ObserveMetrics([]SeriesPoint{{
		Labels:  map[string]string{"__name__": "up", "job": "app", "cluster": "prod", "__replica__": "b", "tenant": "t1"},
		Samples: 1,
	}})
	report := m.Snapshot()
	if report.Totals.Metrics.Samples < 1 {
		t.Fatalf("expected samples after leader expiry, got %#v", report.Totals.Metrics)
	}
}

func TestActiveSeriesPurge(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ActiveSeriesWindow = 10 * time.Millisecond
	m := mustNew(t, cfg)

	m.ObserveMetrics([]SeriesPoint{{Labels: map[string]string{"__name__": "up", "job": "app"}, Samples: 1}})
	if m.Snapshot().Totals.Metrics.ActiveSeries != 1 {
		t.Fatal("expected 1 active series")
	}
	ageSeriesAndLeaders(t, m, time.Hour)
	m.Purge()
	if got := m.Snapshot().Totals.Metrics.ActiveSeries; got != 0 {
		t.Fatalf("active series after idle purge = %d, want 0", got)
	}
}

func TestActiveSeriesBucketFacetInvariant(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Facet.Enabled = true
	cfg.Facet.Label = "namespace"
	cfg.ActiveSeriesWindow = 10 * time.Millisecond
	m := mustNew(t, cfg)

	m.ObserveMetrics([]SeriesPoint{
		{Labels: map[string]string{"__name__": "up", "job": "node-exporter", "namespace": "monitoring"}, Samples: 1},
		{Labels: map[string]string{"__name__": "http_requests_total", "service.name": "checkout", "namespace": "shop"}, Samples: 1},
		{Labels: map[string]string{"__name__": "custom"}, Samples: 1},
	})
	assertActiveSeriesInvariant(t, m)

	ageSeriesAndLeaders(t, m, time.Hour)
	m.Purge()
	if got := m.Snapshot().Totals.Metrics.ActiveSeries; got != 0 {
		t.Fatalf("after purge AS = %d, want 0", got)
	}
	assertActiveSeriesInvariant(t, m)
}

func assertActiveSeriesInvariant(t *testing.T, m *Meter) {
	t.Helper()
	report := m.Snapshot()
	var bucketSum int64
	for _, g := range report.BySource {
		bucketSum += g.Metrics.ActiveSeries
	}
	if bucketSum != report.Totals.Metrics.ActiveSeries {
		t.Fatalf("by_source AS sum %d != totals %d", bucketSum, report.Totals.Metrics.ActiveSeries)
	}
	if report.ByFacet != nil {
		var facetSum int64
		for _, g := range report.ByFacet {
			facetSum += g.Metrics.ActiveSeries
		}
		if facetSum != report.Totals.Metrics.ActiveSeries {
			t.Fatalf("by_facet AS sum %d != totals %d", facetSum, report.Totals.Metrics.ActiveSeries)
		}
	}
}

func ageSeriesAndLeaders(t *testing.T, m *Meter, age time.Duration) {
	t.Helper()
	past := time.Now().Add(-age)
	m.mu.Lock()
	defer m.mu.Unlock()
	for hash := range m.seriesLastSeen {
		m.seriesLastSeen[hash] = past
	}
	for key, leader := range m.haLeaders {
		leader.lastSeen = past
		m.haLeaders[key] = leader
	}
}

func TestPurgeIntervalDerivedFromWindow(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ActiveSeriesWindow = 20 * time.Minute
	cfg.PurgeInterval = 0
	m := mustNew(t, cfg)
	if m.cfg.PurgeInterval != 5*time.Second {
		t.Fatalf("purge_interval = %s, want 5s cap", m.cfg.PurgeInterval)
	}
}

func TestBackgroundPurgeExpiresWithoutIngest(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ActiveSeriesWindow = time.Hour
	cfg.PurgeInterval = 15 * time.Millisecond
	m := mustNew(t, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.RunPurge(ctx)

	m.ObserveMetrics([]SeriesPoint{{Labels: map[string]string{"__name__": "up", "job": "app"}, Samples: 1}})
	ageSeriesAndLeaders(t, m, 2*time.Hour)

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if m.Snapshot().Totals.Metrics.ActiveSeries == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("background purge did not expire series; AS=%d", m.Snapshot().Totals.Metrics.ActiveSeries)
}

func TestLogsAndTracesSplitBySignal(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Facet.Enabled = true
	cfg.Facet.Label = "namespace"
	m := mustNew(t, cfg)

	m.ObserveMetrics([]SeriesPoint{
		{Labels: map[string]string{"__name__": "up", "service.name": "checkout", "namespace": "shop"}, Samples: 4},
	})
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
	if report.Totals.Metrics.ActiveSeries != 1 || report.Totals.Metrics.Samples != 4 {
		t.Fatalf("metrics totals = %#v", report.Totals.Metrics)
	}
	if report.Totals.Logs.Lines != 2 || report.Totals.Logs.Bytes != 100 {
		t.Fatalf("logs totals = %#v", report.Totals.Logs)
	}
	if report.Totals.Traces.Spans != 3 || report.Totals.Traces.Bytes != 250 {
		t.Fatalf("traces totals = %#v", report.Totals.Traces)
	}
	if report.Totals.Logs.ProjectedGBMonth <= 0 || report.Totals.Traces.ProjectedGBMonth <= 0 {
		t.Fatal("expected distinct log and trace GB projections")
	}
	if report.Totals.Logs.ProjectedGBMonth == report.Totals.Traces.ProjectedGBMonth {
		t.Fatalf("log and trace projections should differ: logs=%v traces=%v",
			report.Totals.Logs.ProjectedGBMonth, report.Totals.Traces.ProjectedGBMonth)
	}
	if report.BySource["node_infra"].Logs.Bytes != 100 {
		t.Fatalf("node_infra logs bytes = %d, want 100", report.BySource["node_infra"].Logs.Bytes)
	}
	if report.BySource["apps"].Traces.Bytes != 250 {
		t.Fatalf("apps traces bytes = %d, want 250", report.BySource["apps"].Traces.Bytes)
	}
	if report.BySource["apps"].Metrics.Samples != 4 {
		t.Fatalf("apps metrics samples = %d, want 4", report.BySource["apps"].Metrics.Samples)
	}
}

func TestIntegrationsAndUnclassifiedBuckets(t *testing.T) {
	m := mustNew(t, DefaultConfig())
	m.ObserveMetrics([]SeriesPoint{
		{Labels: map[string]string{"__name__": "up", "job": "integrations/mysql"}, Samples: 1},
		{Labels: map[string]string{"__name__": "custom_metric"}, Samples: 1},
	})
	report := m.Snapshot()
	if report.BySource["integrations"].Metrics.Samples != 1 {
		t.Fatalf("integrations samples = %d, want 1", report.BySource["integrations"].Metrics.Samples)
	}
	if report.BySource["unclassified"].Metrics.Samples != 1 {
		t.Fatalf("unclassified samples = %d, want 1", report.BySource["unclassified"].Metrics.Samples)
	}
}

func TestFacetOverflowUsesOther(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Facet.Enabled = true
	cfg.Facet.Label = "namespace"
	cfg.Facet.TopN = 1
	m := mustNew(t, cfg)

	m.ObserveLogs(LogBatch{Labels: map[string]string{"namespace": "a", "job": "app"}, Lines: 1, Bytes: 10})
	m.ObserveLogs(LogBatch{Labels: map[string]string{"namespace": "b", "job": "app"}, Lines: 1, Bytes: 20})

	report := m.Snapshot()
	if _, ok := report.ByFacet["a"]; !ok {
		t.Fatal("expected facet a")
	}
	if report.ByFacet["__other__"].Logs.Bytes != 20 {
		t.Fatalf("__other__ bytes = %d, want 20", report.ByFacet["__other__"].Logs.Bytes)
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
	content := []byte("listen: \":9999\"\ngrpc_listen: \":9998\"\nui_listen: \":12355\"\nenable_ha_dedup: false\n")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":9999" || cfg.GRPCListen != ":9998" || cfg.UIListen != ":12355" || cfg.EnableHADedup {
		t.Fatalf("unexpected config: %#v", cfg)
	}
}

func TestLoadConfigAllowsEmptyUIListen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "noui.yaml")
	if err := os.WriteFile(path, []byte("ui_listen: \"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UIListen != "" {
		t.Fatalf("ui_listen = %q, want empty", cfg.UIListen)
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

func TestLoadConfigRejectsInvalidListen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad-listen.yaml")
	if err := os.WriteFile(path, []byte("listen: \"not-a-listen-addr\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("expected invalid listen error")
	}
}

func TestLoadConfigRejectsDuplicateBuckets(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dup.yaml")
	content := []byte("buckets:\n  - name: apps\n  - name: apps\n")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("expected duplicate bucket error")
	}
}

func TestLoadConfigRejectsDeniedFacetLabel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "facet.yaml")
	content := []byte("facet:\n  enabled: true\n  label: pod\n  deny: [pod, instance]\n")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("expected denied facet label error")
	}
}

func TestLoadConfigRejectsEmptyFacetLabelWhenEnabled(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "facet-empty.yaml")
	content := []byte("facet:\n  enabled: true\n  label: \"\"\n")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("expected empty facet label error")
	}
}

func TestLoadConfigRejectsMatcherWithoutLabel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "matcher.yaml")
	content := []byte("buckets:\n  - name: bad\n    matchers:\n      - regex: \".*\"\n")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("expected empty matcher label error")
	}
}

func TestConfigBucketNames(t *testing.T) {
	cfg := DefaultConfig()
	names := cfg.BucketNames()
	if len(names) != len(cfg.Buckets) || names[0] != "node_infra" {
		t.Fatalf("unexpected bucket names: %#v", names)
	}
}

func TestLoadConfigRejectsNegativeWindow(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "neg.yaml")
	if err := os.WriteFile(path, []byte("active_series_window: -1m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("expected negative window error")
	}
}

func TestLoadConfigRejectsHugePurgeInterval(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "purge.yaml")
	if err := os.WriteFile(path, []byte("purge_interval: 2m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("expected purge_interval cap error")
	}
}

func TestLoadConfigRejectsHugeTopN(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "topn.yaml")
	if err := os.WriteFile(path, []byte("facet:\n  top_n: 100000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("expected top_n cap error")
	}
}

func TestLoadConfigRejectsHugeMaxBodyBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "body.yaml")
	if err := os.WriteFile(path, []byte("max_body_bytes: 9999999999\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("expected max_body_bytes cap error")
	}
}

func TestNewSurfacesCompileError(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Buckets = []BucketConfig{{Name: "a"}, {Name: "a"}}
	if _, err := New(cfg); err == nil {
		t.Fatal("expected duplicate bucket error from New")
	}
}

func TestWriteReportFileAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "report.json")
	m := mustNew(t, DefaultConfig())
	m.ObserveLogs(LogBatch{Labels: map[string]string{"job": "apps"}, Bytes: 12, Lines: 1})
	if err := WriteReportFile(path, m.Snapshot()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"confidence"`) {
		t.Fatalf("expected report JSON, got %s", b)
	}
}

func TestLoadConfigRejectsCheckpointWithoutPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cp.yaml")
	if err := os.WriteFile(path, []byte("checkpoint:\n  enabled: true\n  interval: 1m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("expected checkpoint.path required error")
	}
}

func TestCaptureConfidenceLevels(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{30 * time.Minute, "low"},
		{6 * time.Hour, "medium"},
		{24 * time.Hour, "high"},
		{48 * time.Hour, "high"},
	}
	for _, tc := range cases {
		got, note := confidenceFor(tc.d)
		if got != tc.want {
			t.Fatalf("duration %v: confidence=%q want %q", tc.d, got, tc.want)
		}
		if note == "" {
			t.Fatalf("duration %v: expected confidence note", tc.d)
		}
	}

	m := mustNew(t, DefaultConfig())
	report := m.Snapshot()
	if report.Confidence != "low" {
		t.Fatalf("fresh capture confidence = %q, want low", report.Confidence)
	}
	found := false
	for _, note := range report.Notes {
		if strings.Contains(note, "under 1 hour") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected low-confidence note, got %#v", report.Notes)
	}
}

func TestReportNotesDescribeHistogramCounting(t *testing.T) {
	report := mustNew(t, DefaultConfig()).Snapshot()
	found := false
	for _, note := range report.Notes {
		if strings.Contains(strings.ToLower(note), "histogram") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected histogram counting note, got %#v", report.Notes)
	}
}

func TestReportProjectionMath(t *testing.T) {
	c := counters{
		metrics: MetricsCounters{Samples: 60},
		logs:    LogsCounters{Bytes: 1_000_000_000},
	}
	out := enrichGroup(c, time.Minute)
	if out.Metrics.SamplesPerSecond != 1 {
		t.Fatalf("samples/s = %v, want 1", out.Metrics.SamplesPerSecond)
	}
	if out.Metrics.ProjectedDPM != 60 {
		t.Fatalf("dpm = %v, want 60", out.Metrics.ProjectedDPM)
	}
	wantGB := (1_000_000_000.0 / 60.0 * secondsPerMonth) / 1_000_000_000
	if out.Logs.ProjectedGBMonth < wantGB*0.99 || out.Logs.ProjectedGBMonth > wantGB*1.01 {
		t.Fatalf("projected_gb_month = %v, want ~%v", out.Logs.ProjectedGBMonth, wantGB)
	}
}

func TestConcurrentFacetObserveRaceFree(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Facet.Enabled = true
	cfg.Facet.Label = "namespace"
	cfg.Facet.TopN = 50
	m := mustNew(t, cfg)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				ns := "ns-" + string(rune('a'+((i+j)%8)))
				m.ObserveLogs(LogBatch{
					Labels: map[string]string{"namespace": ns, "job": "apps"},
					Bytes:  10,
					Lines:  1,
				})
				m.ObserveTraces(TraceBatch{
					Attrs: map[string]string{"namespace": ns, "job": "apps"},
					Bytes: 10,
					Spans: 1,
				})
				m.ObserveMetrics([]SeriesPoint{{
					Labels:  map[string]string{"namespace": ns, "job": "apps", "__name__": "up"},
					Samples: 1,
				}})
				_ = m.Snapshot()
			}
		}(i)
	}
	wg.Wait()
}
