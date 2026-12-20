package ollama

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	wrapper "github.com/olohmann/copilot-model-bridge/internal/copilot"
)

type modelCatalog interface {
	ListModels(context.Context) ([]wrapper.Model, error)
	LookupModel(ctx context.Context, id string) (wrapper.Model, bool, error)
}

// Tags returns the handler for GET /api/tags: the models in the account's
// model picker.
func Tags(client modelCatalog, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		models, err := client.ListModels(r.Context())
		if err != nil {
			writeCatalogError(w, err, logger)
			return
		}
		data := make([]ModelInfo, 0, len(models))
		for _, m := range models {
			data = append(data, ModelInfo{
				Name:       m.ID,
				Model:      m.ID,
				ModifiedAt: m.FirstSeen.UTC().Format(time.RFC3339),
				Details:    details(m),
			})
		}
		WriteJSON(w, http.StatusOK, TagsResponse{Models: data})
	}
}

// Show returns the handler for POST /api/show.
func Show(client modelCatalog, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		var req ShowRequest
		if !decodeRequest(w, r, &req) {
			return
		}
		id := req.Model
		if id == "" {
			id = req.Name
		}
		if id == "" {
			WriteError(w, http.StatusBadRequest, "model is required")
			return
		}
		m, listed, err := client.LookupModel(r.Context(), id)
		if err != nil {
			writeCatalogError(w, err, logger)
			return
		}
		if !listed {
			WriteError(w, http.StatusNotFound, "model '"+id+"' not found")
			return
		}
		family := family(m)
		info := map[string]any{"general.architecture": family, "general.basename": m.ID}
		if m.ContextWindow != nil {
			info[family+".context_length"] = *m.ContextWindow
		}
		WriteJSON(w, http.StatusOK, ShowResponse{
			Modelfile:    "# Served by GitHub Copilot through copilot-model-bridge\nFROM " + m.ID + "\n",
			Details:      details(m),
			ModelInfo:    info,
			Capabilities: capabilities(m),
			ModifiedAt:   m.FirstSeen.UTC().Format(time.RFC3339),
		})
	}
}

// Ps returns the handler for GET /api/ps. Copilot models are never loaded
// locally, so the list is always empty.
func Ps() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, PsResponse{Models: []any{}})
	}
}

func family(m wrapper.Model) string {
	if m.Vendor == "" {
		return "copilot"
	}
	return strings.ToLower(m.Vendor)
}

func details(m wrapper.Model) ModelDetails {
	return ModelDetails{Format: "copilot", Family: family(m), Families: []string{family(m)}}
}

// capabilities lists the model's features in Ollama's vocabulary.
func capabilities(m wrapper.Model) []string {
	caps := []string{"completion"}
	if m.ToolCalls {
		caps = append(caps, "tools")
	}
	if m.Vision {
		caps = append(caps, "vision")
	}
	if len(m.ReasoningEfforts) > 0 {
		caps = append(caps, "thinking")
	}
	return caps
}

func writeCatalogError(w http.ResponseWriter, err error, logger *slog.Logger) {
	logger.Error("failed to list models", "error", err)
	if e, ok := wrapper.AsError(err); ok && e.Status == http.StatusUnauthorized {
		WriteError(w, e.Status, e.Message)
		return
	}
	WriteError(w, http.StatusBadGateway, "failed to list models")
}
