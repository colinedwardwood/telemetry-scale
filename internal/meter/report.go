package meter

import "time"

const secondsPerMonth = 30 * 24 * 60 * 60

type Report struct {
	Capture    CaptureInfo            `json:"capture"`
	Confidence string                 `json:"confidence"`
	Totals     SignalGroup            `json:"totals"`
	BySource   map[string]SignalGroup `json:"by_source"`
	ByFacet    map[string]SignalGroup `json:"by_facet,omitempty"`
	Notes      []string               `json:"notes"`
}

type CaptureInfo struct {
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	Duration  string    `json:"duration"`
	Seconds   float64   `json:"seconds"`
}

// SignalGroup holds quote-input counters split by telemetry signal.
type SignalGroup struct {
	Metrics MetricsCounters `json:"metrics"`
	Logs    LogsCounters    `json:"logs"`
	Traces  TracesCounters  `json:"traces"`
}

type MetricsCounters struct {
	ActiveSeries     int64   `json:"active_series,omitempty"`
	Samples          int64   `json:"samples,omitempty"`
	Requests         int64   `json:"requests,omitempty"`
	SamplesPerSecond float64 `json:"samples_per_second,omitempty"`
	ProjectedDPM     float64 `json:"projected_dpm,omitempty"`
}

type LogsCounters struct {
	Lines            int64   `json:"lines,omitempty"`
	Bytes            int64   `json:"bytes,omitempty"`
	Requests         int64   `json:"requests,omitempty"`
	BytesPerSecond   float64 `json:"bytes_per_second,omitempty"`
	ProjectedGBMonth float64 `json:"projected_gb_month,omitempty"`
}

type TracesCounters struct {
	Spans            int64   `json:"spans,omitempty"`
	Bytes            int64   `json:"bytes,omitempty"`
	Requests         int64   `json:"requests,omitempty"`
	BytesPerSecond   float64 `json:"bytes_per_second,omitempty"`
	ProjectedGBMonth float64 `json:"projected_gb_month,omitempty"`
}

type counters struct {
	metrics MetricsCounters
	logs    LogsCounters
	traces  TracesCounters
}

func enrichGroup(c counters, d time.Duration) SignalGroup {
	seconds := d.Seconds()
	out := SignalGroup{
		Metrics: c.metrics,
		Logs:    c.logs,
		Traces:  c.traces,
	}
	if seconds <= 0 {
		return out
	}
	if c.metrics.Samples > 0 {
		out.Metrics.SamplesPerSecond = float64(c.metrics.Samples) / seconds
		out.Metrics.ProjectedDPM = out.Metrics.SamplesPerSecond * 60
	}
	if c.logs.Bytes > 0 {
		out.Logs.BytesPerSecond = float64(c.logs.Bytes) / seconds
		out.Logs.ProjectedGBMonth = (out.Logs.BytesPerSecond * secondsPerMonth) / 1_000_000_000
	}
	if c.traces.Bytes > 0 {
		out.Traces.BytesPerSecond = float64(c.traces.Bytes) / seconds
		out.Traces.ProjectedGBMonth = (out.Traces.BytesPerSecond * secondsPerMonth) / 1_000_000_000
	}
	return out
}

func enrichGroupMap(in map[string]*counters, d time.Duration) map[string]SignalGroup {
	out := make(map[string]SignalGroup, len(in))
	for k, v := range in {
		out[k] = enrichGroup(*v, d)
	}
	return out
}

func confidenceFor(d time.Duration) (string, string) {
	switch {
	case d < time.Hour:
		return "low", "Capture is under 1 hour; monthly projections are low confidence."
	case d < 24*time.Hour:
		return "medium", "Capture is under 24 hours; treat monthly projections as directional."
	default:
		return "high", "Capture is at least 24 hours; projections are more representative if load is steady."
	}
}
