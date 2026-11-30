package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/savak1990/vk-llm-on-demand/internal/controller"
)

type modelStatusObject struct {
	Value string `json:"value"`
}

type modelObject struct {
	ID      string             `json:"id"`
	Object  string             `json:"object"`
	Created int64              `json:"created"`
	OwnedBy string             `json:"owned_by"`
	Status  *modelStatusObject `json:"status,omitempty"`
}

type modelsList struct {
	Object string        `json:"object"`
	Data   []modelObject `json:"data"`
}

// prewarmTimeout bounds the background start a presence call triggers.
const prewarmTimeout = 10 * time.Second

func modelStatus(s controller.State) string {
	switch s {
	case controller.Ready, controller.Serving:
		return "loaded"
	case controller.Searching, controller.Creating, controller.Booting, controller.Loading:
		return "loading"
	default:
		return "unloaded"
	}
}

// handleModels reads only the in-memory state, so it answers at once in
// every state; Open WebUI drops a connection whose list takes 10 s.
func (g *Gateway) handleModels(w http.ResponseWriter, _ *http.Request) {
	resp := modelsList{
		Object: "list",
		Data: []modelObject{{
			ID:      g.deps.Config.ModelAlias,
			Object:  "model",
			Created: g.startedAt.Unix(),
			OwnedBy: "gpu-on-demand",
			Status:  &modelStatusObject{Value: modelStatus(g.deps.Controller.State())},
		}},
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (g *Gateway) handleV1Models(w http.ResponseWriter, r *http.Request) {
	g.maybePrewarm(r)
	g.handleModels(w, r)
}

func (g *Gateway) maybePrewarm(r *http.Request) {
	if g.shuttingDown.Load() || !g.onDemand() || !g.deps.Config.OnDemand.PrewarmEnabled || r.Header.Get("X-VKLLM-Prewarm") == "" {
		return
	}
	keyID := keyIDOf(r)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), prewarmTimeout)
	go func() {
		defer cancel()
		if _, err := g.deps.Controller.Prewarm(ctx, keyID); err != nil {
			g.deps.Log.Debug("gateway: prewarm not started", "key_id", keyID, "err", err)
		}
	}()
}
