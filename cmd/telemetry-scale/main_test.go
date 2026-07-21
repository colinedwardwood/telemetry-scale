package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/colin/telemetry-scale/internal/meter"
	"github.com/colin/telemetry-scale/internal/server"
)

func TestFetchReport(t *testing.T) {
	m, err := meter.New(meter.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(server.New(m).Handler())
	t.Cleanup(ts.Close)

	body, err := fetchReport(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"confidence"`) {
		t.Fatalf("expected report JSON, got %s", body)
	}
}

func TestFetchReportRejectsNonHTTPScheme(t *testing.T) {
	if _, err := fetchReport("file:///etc/passwd"); err == nil {
		t.Fatal("expected scheme error")
	}
	if _, err := fetchReport("ftp://example.com"); err == nil {
		t.Fatal("expected scheme error")
	}
}
