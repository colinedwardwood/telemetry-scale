package meter

import (
	"context"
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
	total          counters
	byBucket       map[string]*counters
	byFacet        map[string]*counters
	haLeaders      map[string]haLeader
}

type haLeader struct {
	replica  string
	lastSeen time.Time
}

type seriesMeta struct {
	Bucket string
	Facet  string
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

func New(cfg Config) (*Meter, error) {
	cfg, err := compileConfig(cfg)
	if err != nil {
		return nil, err
	}
	byBucket := make(map[string]*counters, len(cfg.Buckets))
	for _, b := range cfg.Buckets {
		byBucket[b.Name] = &counters{}
	}

	return &Meter{
		cfg:            cfg,
		start:          time.Now(),
		seriesLastSeen: map[uint64]time.Time{},
		seriesMeta:     map[uint64]seriesMeta{},
		byBucket:       byBucket,
		byFacet:        map[string]*counters{},
		haLeaders:      map[string]haLeader{},
	}, nil
}

// RunPurge expires stale active series and HA leaders on cfg.PurgeInterval until
// ctx is cancelled. Call from the process owner (same pattern as checkpoints).
func (m *Meter) RunPurge(ctx context.Context) {
	interval := m.cfg.PurgeInterval
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Purge()
		}
	}
}

// Purge expires stale active series and HA leaders. Tests may call it after
// advancing last-seen timestamps past ActiveSeriesWindow.
func (m *Meter) Purge() {
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeLocked(now)
}

func (m *Meter) ObserveMetrics(points []SeriesPoint) {
	now := time.Now()

	m.mu.Lock()
	defer m.mu.Unlock()

	m.total.metrics.Requests++
	for _, p := range points {
		labels := normalizeLabels(p.Labels)
		if m.cfg.EnableHADedup && !m.acceptHALocked(labels, now) {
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
			c.metrics.ActiveSeries++
		}
		c.metrics.Samples += samples
		m.total.metrics.Samples += samples

		if facet != "" {
			fc := m.facetCountersLocked(facet)
			if !existed {
				fc.metrics.ActiveSeries++
			}
			fc.metrics.Samples += samples
		}
	}
}

func (m *Meter) ObserveLogs(batch LogBatch) {
	labels := normalizeLabels(batch.Labels)

	m.mu.Lock()
	defer m.mu.Unlock()
	bucket := m.bucketFor(labels)
	facet := m.facetValue(labels)

	m.total.logs.Requests++
	m.total.logs.Lines += batch.Lines
	m.total.logs.Bytes += batch.Bytes

	c := m.bucketCountersLocked(bucket)
	c.logs.Lines += batch.Lines
	c.logs.Bytes += batch.Bytes

	if facet != "" {
		fc := m.facetCountersLocked(facet)
		fc.logs.Lines += batch.Lines
		fc.logs.Bytes += batch.Bytes
	}
}

func (m *Meter) ObserveTraces(batch TraceBatch) {
	attrs := normalizeLabels(batch.Attrs)

	m.mu.Lock()
	defer m.mu.Unlock()
	bucket := m.bucketFor(attrs)
	facet := m.facetValue(attrs)

	m.total.traces.Requests++
	m.total.traces.Spans += batch.Spans
	m.total.traces.Bytes += batch.Bytes

	c := m.bucketCountersLocked(bucket)
	c.traces.Spans += batch.Spans
	c.traces.Bytes += batch.Bytes

	if facet != "" {
		fc := m.facetCountersLocked(facet)
		fc.traces.Spans += batch.Spans
		fc.traces.Bytes += batch.Bytes
	}
}

func (m *Meter) Snapshot() Report {
	now := time.Now()

	m.mu.RLock()
	total := m.total
	total.metrics.ActiveSeries = int64(len(m.seriesLastSeen))
	byBucket := make(map[string]*counters, len(m.byBucket))
	for k, v := range m.byBucket {
		cp := *v
		byBucket[k] = &cp
	}
	byFacet := make(map[string]*counters, len(m.byFacet))
	for k, v := range m.byFacet {
		cp := *v
		byFacet[k] = &cp
	}
	start := m.start
	m.mu.RUnlock()

	duration := now.Sub(start)
	confidence, confidenceNote := confidenceFor(duration)
	return Report{
		Capture: CaptureInfo{
			StartedAt: start,
			EndedAt:   now,
			Duration:  duration.String(),
			Seconds:   duration.Seconds(),
		},
		Confidence: confidence,
		Totals:     enrichGroup(total, duration),
		BySource:   enrichGroupMap(byBucket, duration),
		ByFacet:    enrichGroupMap(byFacet, duration),
		Notes: []string{
			"These are telemetry sizing inputs for a quote, not a price.",
			"Monthly GB projections assume the capture window is representative.",
			confidenceNote,
			"Metrics, logs, and traces are counted separately.",
			"For classic/native/exponential histograms, each histogram datapoint contributes its bucket count toward samples (minimum 1). Series identity is still one series per metric+label set.",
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

func (m *Meter) bucketCountersLocked(name string) *counters {
	c, ok := m.byBucket[name]
	if !ok {
		c = &counters{}
		m.byBucket[name] = c
	}
	return c
}

func (m *Meter) facetCountersLocked(name string) *counters {
	c, ok := m.byFacet[name]
	if !ok {
		c = &counters{}
		m.byFacet[name] = c
	}
	return c
}

func (m *Meter) acceptHALocked(labels map[string]string, now time.Time) bool {
	cluster := labels["cluster"]
	replica := labels["__replica__"]
	if cluster == "" || replica == "" {
		return true
	}

	key := labels["tenant"] + "/" + cluster
	leader, ok := m.haLeaders[key]
	if !ok {
		m.haLeaders[key] = haLeader{replica: replica, lastSeen: now}
		return true
	}
	if leader.replica == replica {
		leader.lastSeen = now
		m.haLeaders[key] = leader
		return true
	}
	return false
}

func (m *Meter) purgeLocked(now time.Time) {
	cutoff := now.Add(-m.cfg.ActiveSeriesWindow)
	for hash, lastSeen := range m.seriesLastSeen {
		if lastSeen.Before(cutoff) {
			delete(m.seriesLastSeen, hash)
			delete(m.seriesMeta, hash)
		}
	}
	for key, leader := range m.haLeaders {
		if leader.lastSeen.Before(cutoff) {
			delete(m.haLeaders, key)
		}
	}
	m.recountActiveSeriesLocked()
}

func (m *Meter) recountActiveSeriesLocked() {
	for _, c := range m.byBucket {
		c.metrics.ActiveSeries = 0
	}
	for _, c := range m.byFacet {
		c.metrics.ActiveSeries = 0
	}
	for hash := range m.seriesLastSeen {
		meta := m.seriesMeta[hash]
		m.bucketCountersLocked(meta.Bucket).metrics.ActiveSeries++
		if meta.Facet != "" {
			m.facetCountersLocked(meta.Facet).metrics.ActiveSeries++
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
