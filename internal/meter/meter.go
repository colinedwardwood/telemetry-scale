package meter

import (
	"hash/fnv"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	SignalMetrics = "metrics"
	SignalLogs    = "logs"
	SignalTraces  = "traces"
)

type Meter struct {
	cfg   Config
	start time.Time

	mu             sync.RWMutex
	seriesLastSeen map[uint64]time.Time
	seriesMeta     map[uint64]seriesMeta
	total          Counters
	byBucket       map[string]*Counters
	byFacet        map[string]*Counters
	haLeaders      map[string]string
}

type seriesMeta struct {
	Bucket string
	Facet  string
}

type Counters struct {
	ActiveSeries int64 `json:"active_series,omitempty"`
	Samples      int64 `json:"samples,omitempty"`
	Lines        int64 `json:"lines,omitempty"`
	Spans        int64 `json:"spans,omitempty"`
	Bytes        int64 `json:"bytes,omitempty"`
	Requests     int64 `json:"requests,omitempty"`
}

type SeriesPoint struct {
	Labels  map[string]string
	Samples int64
}

type LogBatch struct {
	Labels map[string]string
	Lines  int64
	Bytes  int64
}

type TraceBatch struct {
	Attrs map[string]string
	Spans int64
	Bytes int64
}

func New(cfg Config) *Meter {
	cfg, _ = compileConfig(cfg)
	byBucket := make(map[string]*Counters, len(cfg.Buckets))
	for _, b := range cfg.Buckets {
		byBucket[b.Name] = &Counters{}
	}

	return &Meter{
		cfg:            cfg,
		start:          time.Now(),
		seriesLastSeen: map[uint64]time.Time{},
		seriesMeta:     map[uint64]seriesMeta{},
		byBucket:       byBucket,
		byFacet:        map[string]*Counters{},
		haLeaders:      map[string]string{},
	}
}

func (m *Meter) ObserveMetrics(points []SeriesPoint) {
	now := time.Now()

	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeLocked(now)

	m.total.Requests++
	for _, p := range points {
		labels := normalizeLabels(p.Labels)
		if m.cfg.EnableHADedup && !m.acceptHALocked(labels) {
			continue
		}

		samples := p.Samples
		if samples <= 0 {
			samples = 1
		}
		hash := seriesHash(labels, m.cfg.EnableHADedup)
		_, existed := m.seriesLastSeen[hash]
		m.seriesLastSeen[hash] = now

		bucket := m.bucketFor(labels)
		facet := m.facetValue(labels)
		if !existed {
			m.seriesMeta[hash] = seriesMeta{Bucket: bucket, Facet: facet}
		}
		c := m.bucketCountersLocked(bucket)
		if !existed {
			c.ActiveSeries++
		}
		c.Samples += samples
		m.total.Samples += samples

		if facet != "" {
			fc := m.facetCountersLocked(facet)
			if !existed {
				fc.ActiveSeries++
			}
			fc.Samples += samples
		}
	}
	m.total.ActiveSeries = int64(len(m.seriesLastSeen))
}

func (m *Meter) ObserveLogs(batch LogBatch) {
	labels := normalizeLabels(batch.Labels)
	bucket := m.bucketFor(labels)
	facet := m.facetValue(labels)

	m.mu.Lock()
	defer m.mu.Unlock()
	m.total.Requests++
	m.total.Lines += batch.Lines
	m.total.Bytes += batch.Bytes

	c := m.bucketCountersLocked(bucket)
	c.Lines += batch.Lines
	c.Bytes += batch.Bytes

	if facet != "" {
		fc := m.facetCountersLocked(facet)
		fc.Lines += batch.Lines
		fc.Bytes += batch.Bytes
	}
}

func (m *Meter) ObserveTraces(batch TraceBatch) {
	attrs := normalizeLabels(batch.Attrs)
	bucket := m.bucketFor(attrs)
	facet := m.facetValue(attrs)

	m.mu.Lock()
	defer m.mu.Unlock()
	m.total.Requests++
	m.total.Spans += batch.Spans
	m.total.Bytes += batch.Bytes

	c := m.bucketCountersLocked(bucket)
	c.Spans += batch.Spans
	c.Bytes += batch.Bytes

	if facet != "" {
		fc := m.facetCountersLocked(facet)
		fc.Spans += batch.Spans
		fc.Bytes += batch.Bytes
	}
}

func (m *Meter) Snapshot() Report {
	now := time.Now()

	m.mu.Lock()
	m.purgeLocked(now)
	m.total.ActiveSeries = int64(len(m.seriesLastSeen))

	total := m.total
	byBucket := make(map[string]Counters, len(m.byBucket))
	for k, v := range m.byBucket {
		byBucket[k] = *v
	}
	byFacet := make(map[string]Counters, len(m.byFacet))
	for k, v := range m.byFacet {
		byFacet[k] = *v
	}
	start := m.start
	m.mu.Unlock()

	duration := now.Sub(start)
	return Report{
		Capture: CaptureInfo{
			StartedAt: start,
			EndedAt:   now,
			Duration:  duration.String(),
			Seconds:   duration.Seconds(),
		},
		Totals:   enrichCounters(total, duration),
		BySource: enrichCountersMap(byBucket, duration),
		ByFacet:  enrichCountersMap(byFacet, duration),
		Notes: []string{
			"These are telemetry sizing inputs for a quote, not a price.",
			"Monthly GB projections assume the capture window is representative.",
			"Telemetry payloads are decoded for counting and discarded; this app is not a datastore.",
		},
	}
}

func (m *Meter) bucketFor(labels map[string]string) string {
	for _, b := range m.cfg.Buckets {
		if b.Name == "unclassified" && len(b.Matchers) == 0 {
			continue
		}
		for _, matcher := range b.Matchers {
			value, ok := labels[matcher.Label]
			if matcher.Exists && ok && value != "" {
				return b.Name
			}
			if matcher.re != nil && ok && matcher.re.MatchString(value) {
				return b.Name
			}
		}
	}
	return "unclassified"
}

func (m *Meter) facetValue(labels map[string]string) string {
	if !m.cfg.Facet.Enabled {
		return ""
	}
	for _, denied := range m.cfg.Facet.Deny {
		if m.cfg.Facet.Label == denied {
			return ""
		}
	}
	value := labels[m.cfg.Facet.Label]
	if value == "" {
		value = "__missing__"
	}
	if _, ok := m.byFacet[value]; ok {
		return value
	}
	if len(m.byFacet) >= m.cfg.Facet.TopN {
		return "__other__"
	}
	return value
}

func (m *Meter) bucketCountersLocked(name string) *Counters {
	c, ok := m.byBucket[name]
	if !ok {
		c = &Counters{}
		m.byBucket[name] = c
	}
	return c
}

func (m *Meter) facetCountersLocked(name string) *Counters {
	c, ok := m.byFacet[name]
	if !ok {
		c = &Counters{}
		m.byFacet[name] = c
	}
	return c
}

func (m *Meter) acceptHALocked(labels map[string]string) bool {
	cluster := labels["cluster"]
	replica := labels["__replica__"]
	if cluster == "" || replica == "" {
		return true
	}

	key := labels["tenant"] + "/" + cluster
	leader, ok := m.haLeaders[key]
	if !ok {
		m.haLeaders[key] = replica
		return true
	}
	return leader == replica
}

func (m *Meter) purgeLocked(now time.Time) {
	cutoff := now.Add(-m.cfg.ActiveSeriesWindow)
	for hash, lastSeen := range m.seriesLastSeen {
		if lastSeen.Before(cutoff) {
			delete(m.seriesLastSeen, hash)
			delete(m.seriesMeta, hash)
		}
	}
	for _, c := range m.byBucket {
		c.ActiveSeries = 0
	}
	for _, c := range m.byFacet {
		c.ActiveSeries = 0
	}
	for hash := range m.seriesLastSeen {
		meta := m.seriesMeta[hash]
		m.bucketCountersLocked(meta.Bucket).ActiveSeries++
		if meta.Facet != "" {
			m.facetCountersLocked(meta.Facet).ActiveSeries++
		}
	}
}

func normalizeLabels(labels map[string]string) map[string]string {
	out := make(map[string]string, len(labels)+4)
	for k, v := range labels {
		out[k] = v
	}
	if out["service_name"] == "" && out["service.name"] != "" {
		out["service_name"] = out["service.name"]
	}
	if out["service.name"] == "" && out["service_name"] != "" {
		out["service.name"] = out["service_name"]
	}
	if out["namespace"] == "" && out["k8s.namespace.name"] != "" {
		out["namespace"] = out["k8s.namespace.name"]
	}
	return out
}

func seriesHash(labels map[string]string, stripReplica bool) uint64 {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		if stripReplica && k == "__replica__" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	h := fnv.New64a()
	for _, k := range keys {
		h.Write([]byte(k))
		h.Write([]byte{0})
		h.Write([]byte(labels[k]))
		h.Write([]byte{0})
	}
	return h.Sum64()
}

func LabelsFromString(s string) map[string]string {
	labels := map[string]string{}
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "{")
	s = strings.TrimSuffix(s, "}")
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		labels[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"`)
	}
	return labels
}
