package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/colin/telemetry-scale/internal/meter"
	"github.com/colin/telemetry-scale/internal/server"
)

func TestFetchReport(t *testing.T) {
	s := server.New(meter.New(meter.DefaultConfig()))
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	body, err := fetchReport(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"confidence"`) {
		t.Fatalf("expected report JSON, got %s", body)
	}
}
