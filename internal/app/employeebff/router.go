package employeebff

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/orange-cat-investments/oci/pkg/search/meilisearch"
	"github.com/orange-cat-investments/oci/pkg/versioning"
	"github.com/orange-cat-investments/oci/pkg/waf"
)

// searchCategories is the allowlist of Meilisearch filterable category
// values for employee_knowledge. Unlisted values are rejected rather than
// interpolated into a filter expression.
var searchCategories = map[string]bool{
	"fund": true, "transparency": true, "statement": true, "sop": true,
	"vhr": true, "ticket": true, "asset": true, "incident": true,
	"habitat": true, "hardware": true, "infrastructure_alert": true,
	"trading": true, "perch_dispute": true, "habitat_disruption": true,
	"spillage": true, "unauthorized_treat": true,
}

// SetupRouter creates and configures the production chi.Router for Employee BFF.
func (b *EmployeeBFF) SetupRouter() http.Handler {
	mux := http.NewServeMux()
	b.RegisterRoutes(mux)

	r := chi.NewRouter()
	r.Use(versioning.Middleware(versioning.DefaultConfig()))
	r.Use(waf.Middleware(waf.DefaultConfig()))
	r.Mount("/", mux)

	return r
}

// RegisterRoutes registers all Employee BFF HTTP endpoints on the provided ServeMux.
func (b *EmployeeBFF) RegisterRoutes(mux *http.ServeMux) {
	// 1. Health check endpoint
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	// 2. Auth and CSRF endpoints
	if b.authHandler != nil {
		b.authHandler.RegisterAuthRoutes(mux)
	}

	// 3. Workforce domain routes. Every route is wrapped with session
	// authentication plus double-submit CSRF enforcement for state-changing
	// methods (7.62/7.63); handler-level session/role checks in
	// internal/handler act as defense in depth.
	if b.wfHandler != nil {
		protect := func(next http.Handler) http.Handler {
			return SessionAuthMiddleware(b.sessionStore)(CSRFProtectMiddleware(next))
		}
		b.wfHandler.RegisterRoutes(mux, protect)
	}

	// 4. Operations domain routes
	if b.opsHandler != nil {
		RegisterProtectedOpsRoutes(mux, b.opsHandler, b.sessionStore, b.rateLimiter)
	}

	// 5. Facilities domain routes (delegating to internal-bll over gRPC)
	b.RegisterFacilitiesRoutes(mux)

	// 5b. Quant & Core Invest domain routes
	b.RegisterQuantRoutes(mux)

	// 6. Incident SSE Stream & Broadcast Hub
	if b.incidentBroker != nil {
		sessionAuth := SessionAuthMiddleware(b.sessionStore)
		serviceAuth := InternalServiceAuthMiddleware()

		mux.Handle("GET /api/v1/employee/incidents/stream", sessionAuth(http.HandlerFunc(b.incidentBroker.HandleStream)))
		mux.Handle("GET /employee/incidents/stream", sessionAuth(http.HandlerFunc(b.incidentBroker.HandleStream)))
		mux.Handle("POST /api/v1/employee/incidents/broadcast", serviceAuth(http.HandlerFunc(b.incidentBroker.HandleBroadcast)))
		mux.Handle("POST /employee/incidents/broadcast", serviceAuth(http.HandlerFunc(b.incidentBroker.HandleBroadcast)))
	}

	// 6. Search API
	sessionAuth := SessionAuthMiddleware(b.sessionStore)
	searchHandler := func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		category := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("category")))
		filter := ""
		if category != "" {
			if !searchCategories[category] {
				http.Error(w, `{"error":"invalid search category"}`, http.StatusBadRequest)
				return
			}
			filter = "category = '" + category + "'"
		}
		if b.searchClient == nil {
			http.Error(w, `{"error":"search service unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		res, err := b.searchClient.Search(r.Context(), "employee_knowledge", q, meilisearch.SearchOptions{
			Filter: filter,
			Limit:  25,
		})
		if err != nil {
			http.Error(w, `{"error":"search failed"}`, http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(res)
	}

	mux.Handle("GET /api/v1/employee/search", sessionAuth(http.HandlerFunc(searchHandler)))
	mux.Handle("GET /employee/search", sessionAuth(http.HandlerFunc(searchHandler)))
}
