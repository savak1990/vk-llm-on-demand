package gateway

import (
	"encoding/json"
	"net/http"
	"time"
)

type modelObject struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

type modelsList struct {
	Object string        `json:"object"`
	Data   []modelObject `json:"data"`
}

type anthropicModel struct {
	Type        string `json:"type"`
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	CreatedAt   string `json:"created_at"`
}

type anthropicModelList struct {
	Data    []anthropicModel `json:"data"`
	HasMore bool             `json:"has_more"`
	FirstID string           `json:"first_id"`
	LastID  string           `json:"last_id"`
}

// handleModels answers purely from configuration: no controller call,
// no Admit, no store read, so it works with the GPU stopped.
func (g *Gateway) handleModels(w http.ResponseWriter, r *http.Request) {
	alias := g.deps.Config.ModelAlias
	var resp any = modelsList{
		Object: "list",
		Data:   []modelObject{{ID: alias, Object: "model", Created: g.startedAt.Unix(), OwnedBy: "gpu-on-demand"}},
	}
	if isAnthropic(r) {
		resp = anthropicModelList{
			Data:    []anthropicModel{{Type: "model", ID: alias, DisplayName: alias, CreatedAt: g.startedAt.UTC().Format(time.RFC3339)}},
			FirstID: alias, LastID: alias,
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}
