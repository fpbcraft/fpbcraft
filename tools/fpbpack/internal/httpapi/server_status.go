package httpapi

import (
	"encoding/json"
	"net/http"

	"github.com/fpbcraft/fpbcraft/tools/fpbpack/internal/service"
)

func (s *Server) getPublicServerStatus(w http.ResponseWriter, r *http.Request) {
	if s.publicServerStatus == nil {
		writeError(w, http.StatusServiceUnavailable, "Server status controller unavailable")
		return
	}
	writeJSON(w, http.StatusOK, s.publicServerStatus())
}

func (s *Server) updatePublicServerStatus(w http.ResponseWriter, r *http.Request) {
	if s.setPublicServerStatus == nil {
		writeError(w, http.StatusServiceUnavailable, "Server status controller unavailable")
		return
	}
	var settings service.ServerStatusSettings
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&settings); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	status, err := s.setPublicServerStatus(settings)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) restartMinecraftServer(w http.ResponseWriter, r *http.Request) {
	if s.restartServer == nil {
		writeError(w, http.StatusServiceUnavailable, "Restart control unavailable")
		return
	}
	status, err := s.restartServer(s.backgroundCtx)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, status)
}
