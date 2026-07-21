package meter

import "time"

const secondsPerMonth = 30 * 24 * 60 * 60

type Report struct {
	Capture  CaptureInfo               `json:"capture"`
	Totals   ReportCounters            `json:"totals"`
	BySource map[string]ReportCounters `json:"by_source"`
	ByFacet  map[string]ReportCounters `json:"by_facet,omitempty"`
	Notes    []string                  `json:"notes"`
}

type CaptureInfo struct {
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	Duration  string    `json:"duration"`
	Seconds   float64   `json:"seconds"`
}

type ReportCounters struct {
	Counters
	SamplesPerSecond float64 `json:"samples_per_second,omitempty"`
	ProjectedDPM     float64 `json:"projected_dpm,omitempty"`
	BytesPerSecond   float64 `json:"bytes_per_second,omitempty"`
	ProjectedGBMonth float64 `json:"projected_gb_month,omitempty"`
}

func enrichCounters(c Counters, d time.Duration) ReportCounters {
	seconds := d.Seconds()
	out := ReportCounters{Counters: c}
	if seconds <= 0 {
		return out
	}
	if c.Samples > 0 {
		out.SamplesPerSecond = float64(c.Samples) / seconds
		out.ProjectedDPM = out.SamplesPerSecond * 60
	}
	if c.Bytes > 0 {
		out.BytesPerSecond = float64(c.Bytes) / seconds
		out.ProjectedGBMonth = (out.BytesPerSecond * secondsPerMonth) / 1_000_000_000
	}
	return out
}

func enrichCountersMap(in map[string]Counters, d time.Duration) map[string]ReportCounters {
	out := make(map[string]ReportCounters, len(in))
	for k, v := range in {
		out[k] = enrichCounters(v, d)
	}
	return out
}
