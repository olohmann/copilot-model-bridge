// Package discovery documents the server for people and tools: an HTML page
// listing the account's Copilot models and their changes, and an OpenAPI
// description of every API the server offers. Both are public: they expose
// no prompts, responses or credentials.
package discovery

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"html/template"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/copilot"
)

//go:embed openapi.json
var openAPISpec []byte

//go:embed models.html
var pageSource string

// OpenAPISpec is the OpenAPI 3.1 description of the server's APIs.
func OpenAPISpec(version string) []byte {
	v, _ := json.Marshal(version)
	return bytes.Replace(openAPISpec, []byte(`"__VERSION__"`), v, 1)
}

// OpenAPI serves the OpenAPI description.
func OpenAPI(version string) http.HandlerFunc {
	spec := OpenAPISpec(version)
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(spec)
	}
}

// Catalog is the model catalog the page shows.
type Catalog interface {
	ListAllModels(ctx context.Context) ([]copilot.Model, error)
	ModelChanges() []copilot.ModelChange
}

// newFor is how long a model added to the catalog is marked new.
const newFor = 7 * 24 * time.Hour

var page = template.Must(template.New("models").Funcs(template.FuncMap{
	"tokens": func(n *int) string {
		switch {
		case n == nil:
			return ""
		case *n >= 1000000:
			return strconv.FormatFloat(math.Round(float64(*n)/1e4)/100, 'f', -1, 64) + "M"
		case *n >= 1000:
			return strconv.Itoa((*n+500)/1000) + "k"
		}
		return strconv.Itoa(*n)
	},
	"tokenSort": func(n *int) int {
		if n == nil {
			return 0
		}
		return *n
	},
	"date": func(t time.Time) string { return t.Local().Format("2006-01-02 15:04") },
	"join": strings.Join,
}).Parse(pageSource))

type pageModel struct {
	copilot.Model
	New     bool
	AtStart bool
}

type pageData struct {
	Version   string
	Base      string
	Error     string
	Models    []pageModel
	Counts    map[string]int
	Changes   []copilot.ModelChange
	StartedAt time.Time
}

// ModelsPage serves an HTML table of every model in the account's catalog,
// with the recent catalog changes and the server's base URLs.
func ModelsPage(catalog Catalog, version string, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data := pageData{Version: version, Base: baseURL(r), Counts: map[string]int{}}
		status := http.StatusOK
		models, err := catalog.ListAllModels(r.Context())
		if err != nil {
			status = http.StatusBadGateway
			data.Error = err.Error()
			if e, ok := copilot.AsError(err); ok {
				data.Error = e.Message
				if e.Status == http.StatusUnauthorized {
					status = http.StatusServiceUnavailable
				}
			}
		}
		data.Changes = catalog.ModelChanges()
		added := map[string]bool{}
		for _, c := range data.Changes {
			if c.Change == "added" && time.Since(c.Time) < newFor {
				added[c.Model] = true
			}
		}
		// The first catalog is the baseline: its models were "first seen"
		// when the server started, not when Copilot added them.
		for _, m := range models {
			if data.StartedAt.IsZero() || m.FirstSeen.Before(data.StartedAt) {
				data.StartedAt = m.FirstSeen
			}
		}
		for _, m := range models {
			data.Models = append(data.Models, pageModel{Model: m, New: added[m.ID], AtStart: m.FirstSeen.Equal(data.StartedAt)})
			data.Counts[string(m.Status)]++
		}
		rank := map[copilot.ModelStatus]int{copilot.StatusAvailable: 0, copilot.StatusHidden: 1, copilot.StatusDisabled: 2}
		slices.SortStableFunc(data.Models, func(a, b pageModel) int {
			if d := rank[a.Status] - rank[b.Status]; d != 0 {
				return d
			}
			if d := strings.Compare(a.Vendor, b.Vendor); d != 0 {
				return d
			}
			return strings.Compare(a.Name, b.Name)
		})

		var buf bytes.Buffer
		if err := page.Execute(&buf, data); err != nil {
			logger.Error("rendering models page", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		w.WriteHeader(status)
		_, _ = w.Write(buf.Bytes())
	}
}

// baseURL is the URL clients use to reach this server, as seen in the
// request.
func baseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}
