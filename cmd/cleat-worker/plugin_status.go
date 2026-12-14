package main

import (
	"encoding/json"
	"net/http"
)

func (s *apiServer) servePluginStatuses(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(pluginStatuses(s.worker.plugList))
}
