package gateway

import (
	"encoding/json"
	"net/http"
)

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code"`
}

func writeError(w http.ResponseWriter, status int, errType, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if recorderOf(w).anthropic {
		_, _ = w.Write(anthropicErrorJSON(status, message)) // #nosec G705 -- application/json body from json.Marshal, not HTML
		return
	}
	_ = json.NewEncoder(w).Encode(errorBody{Error: errorDetail{Message: message, Type: errType, Code: code}})
}

const backendUnavailableMessage = "GPU backend is stopped; start it with `vk-llm start`"

// backendUnavailableBody is byte-exact so an SDK's retry/exception logic
// sees identical bytes every time; json.Marshal would not reproduce this
// spacing.
const backendUnavailableBody = `{"error": {"type": "server_error", "code": "backend_unavailable", "message": "` + backendUnavailableMessage + `"}}`

func writeBackendUnavailable(w http.ResponseWriter) {
	if recorderOf(w).anthropic {
		writeError(w, http.StatusServiceUnavailable, "", "", backendUnavailableMessage)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(backendUnavailableBody))
}

func backendUnavailableSSE() string {
	return "data: " + backendUnavailableBody + "\n\ndata: [DONE]\n\n"
}
