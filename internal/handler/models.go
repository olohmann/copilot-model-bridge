package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/copilot"
	"github.com/olohmann/copilot-model-bridge/internal/oai"
)

type modelLister interface {
	ListAllModels(context.Context) ([]copilot.Model, error)
}

// Models returns the handler for GET /v1/models. By default it lists the
// models in the account's model picker; ?all=true adds hidden and
// policy-disabled ones. Anthropic clients (anthropic-version header) see only
// models served by the Messages API.
func Models(client modelLister, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			oai.WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error")
			return
		}
		models, ok := listModels(w, r, client, logger)
		if !ok {
			return
		}
		all := r.URL.Query().Get("all") == "true"
		anthropic := r.Header.Get("anthropic-version") != ""
		resp := oai.ModelListResponse{Object: "list", Data: []oai.ModelObject{}}
		for _, m := range models {
			if !all && m.Status != copilot.StatusAvailable {
				continue
			}
			if anthropic && !m.Supports("/v1/messages") {
				continue
			}
			resp.Data = append(resp.Data, modelObject(m))
		}
		if n := len(resp.Data); n > 0 {
			resp.FirstID, resp.LastID = &resp.Data[0].ID, &resp.Data[n-1].ID
		}
		oai.WriteJSON(w, http.StatusOK, resp)
	}
}

// Model returns the handler for GET /v1/models/{id}. It finds any catalog
// model, including hidden and policy-disabled ones.
func Model(client modelLister, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		models, ok := listModels(w, r, client, logger)
		if !ok {
			return
		}
		for _, m := range models {
			if m.ID == id {
				oai.WriteJSON(w, http.StatusOK, modelObject(m))
				return
			}
		}
		writeNotFound(w, "model '"+id+"' not found")
	}
}

func listModels(w http.ResponseWriter, r *http.Request, client modelLister, logger *slog.Logger) ([]copilot.Model, bool) {
	models, err := client.ListAllModels(r.Context())
	if err == nil {
		return models, true
	}
	logger.Error("failed to list models", "error", err)
	if e, ok := copilot.AsError(err); ok && e.Status == http.StatusUnauthorized {
		oai.WriteError(w, e.Status, e.Message, "authentication_error")
	} else {
		oai.WriteError(w, http.StatusBadGateway, "failed to list models", "server_error")
	}
	return nil, false
}

// writeNotFound writes a 404 that both OpenAI and Anthropic clients parse.
func writeNotFound(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":  "error",
		"error": map[string]any{"type": "not_found_error", "message": message, "code": "model_not_found", "param": nil},
	})
}

func modelObject(m copilot.Model) oai.ModelObject {
	name := m.Name
	if name == "" {
		name = m.ID
	}
	return oai.ModelObject{
		ID:                        m.ID,
		Object:                    "model",
		Type:                      "model",
		Created:                   m.FirstSeen.Unix(),
		CreatedAt:                 m.FirstSeen.UTC().Format(time.RFC3339),
		OwnedBy:                   "github-copilot",
		DisplayName:               name,
		Name:                      m.Name,
		Vendor:                    m.Vendor,
		Version:                   m.Version,
		Preview:                   m.Preview,
		Status:                    string(m.Status),
		API:                       m.API(),
		Endpoints:                 append([]string{}, m.Endpoints...),
		ContextWindow:             m.ContextWindow,
		MaxPromptTokens:           m.MaxPromptTokens,
		MaxOutputTokens:           m.MaxOutputTokens,
		SupportsVision:            m.Vision,
		SupportsTools:             m.ToolCalls,
		SupportsParallelToolCalls: m.ParallelToolCalls,
		SupportsStructuredOutputs: m.StructuredOutputs,
		SupportsFiles:             m.SupportsFiles(),
		SupportsReasoningEffort:   len(m.ReasoningEfforts) > 0,
		SupportedReasoningEfforts: m.ReasoningEfforts,
	}
}
