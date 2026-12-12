package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"dislocator/backend/internal/auth"
	"dislocator/backend/internal/config"
	"dislocator/backend/internal/handlers"
	"dislocator/backend/internal/openapi"
)

func testRouter() chi.Router {
	mgr := auth.NewManager("test-secret")
	return newRouter(handlers.New(nil, mgr, config.Config{}), mgr, config.Config{})
}

type operation struct {
	Security *[]map[string][]string `json:"security"`
}

func specOperations(t *testing.T) map[string]operation {
	t.Helper()
	var spec struct {
		Paths map[string]map[string]operation `json:"paths"`
	}
	if err := json.Unmarshal(openapi.JSON(), &spec); err != nil {
		t.Fatalf("spec is not valid JSON: %v", err)
	}
	ops := make(map[string]operation)
	for path, methods := range spec.Paths {
		for method, op := range methods {
			ops[strings.ToUpper(method)+" "+path] = op
		}
	}
	return ops
}

// TestSpecMatchesRoutes fails when a route is added without documenting it, or
// the spec documents a route that does not exist.
func TestSpecMatchesRoutes(t *testing.T) {
	routes := make(map[string]bool)
	err := chi.Walk(testRouter(), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method != http.MethodOptions {
			routes[method+" "+route] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ops := specOperations(t)

	var missing, extra []string
	for r := range routes {
		if _, ok := ops[r]; !ok {
			missing = append(missing, r)
		}
	}
	for o := range ops {
		if !routes[o] {
			extra = append(extra, o)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 {
		t.Errorf("routes missing from openapi.json: %v", missing)
	}
	if len(extra) > 0 {
		t.Errorf("openapi.json documents unknown routes: %v", extra)
	}
}

// TestSpecSecurityMatchesRoutes checks that every operation the spec marks as
// protected answers 401 without a token. (Public handlers mostly need the
// database, so they are not called here.)
func TestSpecSecurityMatchesRoutes(t *testing.T) {
	r := testRouter()
	for key, op := range specOperations(t) {
		if op.Security != nil && len(*op.Security) == 0 {
			continue
		}
		method, path, _ := strings.Cut(key, " ")
		path = strings.ReplaceAll(path, "{token}", "00000000-0000-0000-0000-000000000000")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: spec requires auth but got %d without a token", key, rec.Code)
		}
	}
}

func TestOpenAPIServedWithoutAuth(t *testing.T) {
	rec := httptest.NewRecorder()
	testRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("content type %q", ct)
	}
	var spec struct {
		OpenAPI    string `json:"openapi"`
		Components struct {
			Schemas struct {
				DataRow struct {
					Properties map[string]json.RawMessage `json:"properties"`
				} `json:"DataRow"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil {
		t.Fatal(err)
	}
	if spec.OpenAPI != "3.1.0" {
		t.Errorf("openapi version %q", spec.OpenAPI)
	}
	// id + 34 registry columns.
	if n := len(spec.Components.Schemas.DataRow.Properties); n != 35 {
		t.Errorf("DataRow has %d properties, want 35", n)
	}
}

func TestDocsServedWithoutAuth(t *testing.T) {
	rec := httptest.NewRecorder()
	testRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/docs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("content type %q", ct)
	}
	if !strings.Contains(rec.Body.String(), `url: "openapi.json"`) {
		t.Error("docs page does not point at openapi.json")
	}
}
