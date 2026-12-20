package web

import (
	"encoding/json"
	"net/http"

	"github.com/jancona/m17-web/internal/activity"
)

// SetActivity turns on the activity page and API, showing log. Call it
// before the log gets messages.
func (s *Server) SetActivity(log *activity.Log) {
	log.Callsign = s.plat.GatewayCallsign
	s.activity = log
}

// activityJSON is the same, for the dashboard and other pages:
//
//	{"status": {...}, "entries": [...newest first]}
func (s *Server) activityJSON(w http.ResponseWriter, r *http.Request) {
	if s.activity == nil {
		http.NotFound(w, r)
		return
	}
	st, entries := s.activity.Snapshot()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Status  activity.Status  `json:"status"`
		Entries []activity.Entry `json:"entries"`
	}{st, entries})
}
