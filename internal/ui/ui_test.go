package ui

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/colin/telemetry-scale/internal/meter"
)

func TestUIServesPageAndReport(t *testing.T) {
	m, err := meter.New(meter.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	m.ObserveLogs(meter.LogBatch{
		Labels: map[string]string{"job": "apps"},
		Bytes:  100,
		Lines:  2,
	})

	ts := httptest.NewServer(New(m).Handler())
	t.Cleanup(ts.Close)

	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("Content-Type = %q", ct)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "Telemetry Scale") {
		t.Fatalf("expected HTML brand, got %s", string(body)[:min(200, len(body))])
	}

	resp, err = http.Get(ts.URL + "/api/report")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var report meter.Report
	if err := json.NewDecoder(resp.Body).Decode(&report); err != nil {
		t.Fatal(err)
	}
	if report.Totals.Logs.Lines != 2 {
		t.Fatalf("lines = %d, want 2", report.Totals.Logs.Lines)
	}
}
