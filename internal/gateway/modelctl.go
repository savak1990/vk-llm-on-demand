package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/savak1990/vk-llm-on-demand/internal/controller"
)

// modelControlTimeout matches the management API's detached call budget.
const modelControlTimeout = prewarmTimeout

type modelControlRequest struct {
	Model string `json:"model"`
}

func writeModelControl(w http.ResponseWriter, code int, status string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": status})
}

func (g *Gateway) decodeModelControl(w http.ResponseWriter, r *http.Request) bool {
	var req modelControlRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", "the request body is not valid JSON")
		return false
	}
	if req.Model != g.deps.Config.ModelAlias {
		writeError(w, http.StatusNotFound, "invalid_request_error", "model_not_found", "the requested model does not exist")
		return false
	}
	return true
}

func (g *Gateway) handleModelLoad(w http.ResponseWriter, r *http.Request) {
	if !g.decodeModelControl(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), modelControlTimeout)
	defer cancel()
	snap, err := g.deps.Controller.Start(ctx)
	switch {
	case errors.Is(err, controller.ErrGPUUnavailable):
		writeError(w, http.StatusServiceUnavailable, "server_error", "gpu_unavailable", unavailableMessage(snap.Unavailable))
	case err != nil:
		writeError(w, http.StatusInternalServerError, "server_error", "internal_error", "internal error")
	case snap.Public == "READY":
		writeModelControl(w, http.StatusOK, "already_running")
	default:
		writeModelControl(w, http.StatusAccepted, "accepted")
	}
}

func (g *Gateway) handleModelUnload(w http.ResponseWriter, r *http.Request) {
	if !g.decodeModelControl(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), modelControlTimeout)
	defer cancel()
	snap, err := g.deps.Controller.Stop(ctx, false)
	switch {
	case err != nil:
		writeError(w, http.StatusInternalServerError, "server_error", "internal_error", "internal error")
	case snap.Public == "STOPPED":
		writeModelControl(w, http.StatusOK, "already_stopped")
	default:
		writeModelControl(w, http.StatusAccepted, "accepted")
	}
}

func (g *Gateway) handleModelFixed(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Allow", "GET")
	writeError(w, http.StatusMethodNotAllowed, "invalid_request_error", "model_fixed", "the model is set by the deployment")
}
