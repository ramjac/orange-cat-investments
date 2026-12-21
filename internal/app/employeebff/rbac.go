package employeebff

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/orange-cat-investments/oci/pkg/grpcutil"
	"github.com/orange-cat-investments/oci/pkg/session"
	sessionvalkey "github.com/orange-cat-investments/oci/pkg/session/valkey"
)

type EmployeeSession = sessionvalkey.EmployeeSession
type SessionStore = sessionvalkey.EmployeeSessionStore

func NewSessionStore() SessionStore {
	return sessionvalkey.NewMemoryEmployeeSessionStore()
}

type contextKey string

const employeeContextKey contextKey = "employee_session"

func EmployeeFromContext(ctx context.Context) *EmployeeSession {
	if s, ok := ctx.Value(employeeContextKey).(*EmployeeSession); ok {
		return s
	}
	return nil
}

func WithEmployeeSession(ctx context.Context, session *EmployeeSession) context.Context {
	return context.WithValue(ctx, employeeContextKey, session)
}

func GenerateRandomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := crand.Read(b); err != nil {
		return "", fmt.Errorf("failed to generate random token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

func GetCSRFCookie(r *http.Request) string {
	if c, err := r.Cookie("employee_csrf_token"); err == nil && c.Value != "" {
		return c.Value
	}
	if c, err := r.Cookie("__Host-employee-csrf-token"); err == nil && c.Value != "" {
		return c.Value
	}
	return ""
}

func SetCSRFCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     "employee_csrf_token",
		Value:    token,
		Path:     "/",
		HttpOnly: false, // Accessible by frontend JS for double-submit header
		SameSite: http.SameSiteLaxMode,
	})
}

// SessionAuthMiddleware validates employee session cookies or Authorization Bearer header.
func SessionAuthMiddleware(store SessionStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := ""

			// 1. Check cookies: __Host-employee-session first, then employee_session
			if c, err := r.Cookie("__Host-employee-session"); err == nil && c.Value != "" {
				token = c.Value
			} else if c, err := r.Cookie("employee_session"); err == nil && c.Value != "" {
				token = c.Value
			}

			// 2. Check Authorization Bearer header
			if token == "" {
				authHeader := r.Header.Get("Authorization")
				if t, ok := strings.CutPrefix(authHeader, "Bearer "); ok {
					token = t
				}
			}

			if token == "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error": "unauthorized: valid employee session required",
				})
				return
			}

			sess, ok := store.Get(token)
			if !ok {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error": "unauthorized: invalid or expired employee session",
				})
				return
			}

			// Ensure CSRF token is present on session cookie refresh
			if GetCSRFCookie(r) == "" {
				if csrfToken, err := GenerateRandomToken(16); err == nil {
					SetCSRFCookie(w, csrfToken)
				}
			}

			ctx := context.WithValue(r.Context(), employeeContextKey, sess)
			ctx = session.WithEmployeeSession(ctx, sess)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequireRoleMiddleware enforces role-based access control (RBAC).
// Allowed roles: "hr", "facilities", "veterinary", "investment", "ops", "engineering", "admin", "staff"
func RequireRoleMiddleware(allowedRoles ...string) func(http.Handler) http.Handler {
	allowedMap := make(map[string]bool)
	for _, r := range allowedRoles {
		allowedMap[strings.ToLower(strings.TrimSpace(r))] = true
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sess := EmployeeFromContext(r.Context())
			if sess == nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error": "unauthorized: employee session context required for role verification",
				})
				return
			}

			// Admin role always has universal access
			userRole := strings.ToLower(strings.TrimSpace(sess.Role))
			if userRole == "admin" || allowedMap["*"] || allowedMap[userRole] {
				next.ServeHTTP(w, r)
				return
			}

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":          "forbidden: insufficient permissions for employee role",
				"user_role":      sess.Role,
				"required_roles": allowedRoles,
			})
		})
	}
}

// CSRFProtectMiddleware validates double-submit CSRF tokens for mutating requests.
func CSRFProtectMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch:
			headerToken := r.Header.Get("X-CSRF-Token")
			cookieToken := GetCSRFCookie(r)

			if headerToken == "" || cookieToken == "" || headerToken != cookieToken {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error": "forbidden: invalid or missing CSRF token",
				})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// handleProtected registers handler behind session authentication, role
// checks, and (for state-changing methods) double-submit CSRF. The path
// should be the /api/v1/... form; an unversioned alias is registered too.
// This is the shared protected-route helper for all Employee BFF route
// groups (facilities, quant, workforce via router.go's protect chain).
func (b *EmployeeBFF) handleProtected(mux *http.ServeMux, method, path string, handler http.HandlerFunc, roles ...string) {
	var finalHandler http.Handler = handler
	if len(roles) > 0 {
		finalHandler = RequireRoleMiddleware(roles...)(finalHandler)
	}
	if method == http.MethodPost || method == http.MethodPut || method == http.MethodDelete || method == http.MethodPatch {
		finalHandler = CSRFProtectMiddleware(finalHandler)
	}
	finalHandler = SessionAuthMiddleware(b.sessionStore)(finalHandler)
	mux.Handle(method+" "+path, finalHandler)
	if strings.HasPrefix(path, "/api/v1/") {
		mux.Handle(method+" "+strings.TrimPrefix(path, "/api/v1"), finalHandler)
	}
}

// outgoingActorCtx propagates the authenticated employee session as gRPC
// actor metadata so internal-bll can apply fail-closed OPA/Rego checks.
func outgoingActorCtx(r *http.Request) context.Context {
	ctx := r.Context()
	if sess := session.EmployeeFromContext(ctx); sess != nil {
		return grpcutil.WithOutgoingActor(ctx, grpcutil.ActorContext{
			ActorID:    sess.EmployeeID,
			Role:       sess.Role,
			Department: sess.Department,
			Email:      sess.Email,
		})
	}
	return ctx
}

// InternalServiceAuthMiddleware authenticates internal service callers (such as worker or internal BLL)
// via an internal service authorization token or shared secret.
func InternalServiceAuthMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := r.Header.Get("X-Internal-Service-Key")
			if token == "" {
				authHeader := r.Header.Get("Authorization")
				if t, ok := strings.CutPrefix(authHeader, "Bearer "); ok {
					token = t
				}
			}

			expectedKey := os.Getenv("INTERNAL_SERVICE_KEY")
			if expectedKey == "" {
				expectedKey = "oci-internal-service-secret"
			}

			if token != expectedKey {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error": "unauthorized: valid internal service key required",
				})
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}
