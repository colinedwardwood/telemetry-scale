package meter

import "testing"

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
