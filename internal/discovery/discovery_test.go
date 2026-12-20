package discovery

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/copilot"
)

type fakeCatalog struct {
	models  []copilot.Model
	changes []copilot.ModelChange
	err     error
}

func (f fakeCatalog) ListAllModels(context.Context) ([]copilot.Model, error) { return f.models, f.err }
func (f fakeCatalog) ModelChanges() []copilot.ModelChange                    { return f.changes }

func render(t *testing.T, c Catalog) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	ModelsPage(c, "1.2.3", slog.New(slog.NewTextHandler(io.Discard, nil))).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://bridge.local:8080/models", nil))
	return rec
}

func TestModelsPage(t *testing.T) {
	start := time.Now().Add(-time.Hour)
	ctx, big := 200000, 1048576
	rec := render(t, fakeCatalog{
		models: []copilot.Model{
			{ID: "old", Name: "Old", Vendor: "v", Status: copilot.StatusHidden, FirstSeen: start, ContextWindow: &big},
			{ID: "fresh", Name: `<script>alert(1)</script>`, Vendor: "v", Status: copilot.StatusAvailable, FirstSeen: start.Add(time.Minute),
				ContextWindow: &ctx, ToolCalls: true, ReasoningEfforts: []string{"low", "high"}, Endpoints: []string{"/responses"}},
		},
		changes: []copilot.ModelChange{{Time: start.Add(time.Minute), Model: "fresh", Change: "added", Status: copilot.StatusAvailable}},
	})
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("%d %s", rec.Code, rec.Header())
	}
	if strings.Contains(body, "<script>alert") || !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatal("model name is not escaped")
	}
	for _, want := range []string{
		"http://bridge.local:8080/v1", ">1.05M<", `<span class="new">new</span>`, "200k", "low, high", "responses",
		`<span class="chip">tools</span>`, `<span class="muted">at start</span>`, "<code>fresh</code> added (available)",
		"1 available, 1 hidden, 0 disabled",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Index(body, "<code>fresh</code><") > strings.Index(body, "<code>old</code>") {
		t.Error("available models are not listed first")
	}
}

func TestModelsPage_CatalogError(t *testing.T) {
	rec := render(t, fakeCatalog{err: &copilot.Error{Status: http.StatusUnauthorized, Message: "not signed in to GitHub"}})
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "unavailable: not signed in to GitHub") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestOpenAPI_Version(t *testing.T) {
	rec := httptest.NewRecorder()
	OpenAPI(`1.0 "beta"`).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	var spec struct {
		Info struct{ Version string } `json:"info"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil || spec.Info.Version != `1.0 "beta"` {
		t.Fatalf("version = %q, err = %v", spec.Info.Version, err)
	}
}
