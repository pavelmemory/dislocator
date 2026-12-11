package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRequireRole(t *testing.T) {
	m := NewManager("test-secret")
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })

	humans := m.RequireAuth(m.RequireRole(RoleAdmin, RoleViewer)(ok))
	service := m.RequireAuth(m.RequireRole(RoleService)(ok))
	admin := m.RequireAuth(m.RequireAdmin(ok))

	cases := []struct {
		name string
		h    http.Handler
		role string
		want int
	}{
		{"viewer on human route", humans, RoleViewer, http.StatusNoContent},
		{"admin on human route", humans, RoleAdmin, http.StatusNoContent},
		{"service on human route", humans, RoleService, http.StatusForbidden},
		{"service on service route", service, RoleService, http.StatusNoContent},
		{"admin on service route", service, RoleAdmin, http.StatusForbidden},
		{"viewer on admin route", admin, RoleViewer, http.StatusForbidden},
		{"service on admin route", admin, RoleService, http.StatusForbidden},
		{"admin on admin route", admin, RoleAdmin, http.StatusNoContent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tok, _, err := m.Issue("u", tc.role)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("Authorization", "Bearer "+tok)
			rec := httptest.NewRecorder()
			tc.h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}

	// No token at all.
	rec := httptest.NewRecorder()
	service.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: status = %d, want 401", rec.Code)
	}
}

func TestServiceTokenIsShortLived(t *testing.T) {
	m := NewManager("test-secret")
	_, exp, err := m.Issue("bot", RoleService)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Until(exp); d > ServiceTTL+time.Minute {
		t.Fatalf("service token lives %s, want <= %s", d, ServiceTTL)
	}
	_, exp, _ = m.Issue("alice", RoleViewer)
	if d := time.Until(exp); d < TTL-time.Minute {
		t.Fatalf("viewer token lives %s, want ~%s", d, TTL)
	}
}
