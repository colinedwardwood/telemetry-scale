package ui

import (
	"encoding/json"
	"net/http"

	"github.com/colin/telemetry-scale/internal/meter"
)

// Server is a read-only live view of meter snapshots on a separate port from ingest.
type Server struct {
	meter *meter.Meter
	mux   *http.ServeMux
}

func New(m *meter.Meter) *Server {
	s := &Server{meter: m, mux: http.NewServeMux()}
	s.mux.HandleFunc("/", s.handleIndex)
	s.mux.HandleFunc("/api/report", s.handleReport)
	return s
}

func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(indexHTML))
}

func (s *Server) handleReport(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(s.meter.Snapshot())
}
