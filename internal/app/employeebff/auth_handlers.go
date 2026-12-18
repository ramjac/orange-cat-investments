package employeebff

import (
	crand "crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	cachevalkey "github.com/orange-cat-investments/oci/pkg/cache/valkey"
)

type AuthHandler struct {
	store       SessionStore
	forgejoURL  string
	httpClient  *http.Client
	isProd      bool
	oauthCfg    ForgejoOAuthConfig
	oauthStates forgejoStateStore
	// directory resolves Forgejo identities to workforce employees so the
	// session carries the system-of-record role/department (nil = disabled).
	directory employeeDirectory
}

func NewAuthHandler(store SessionStore, forgejoURL string, isProd bool) *AuthHandler {
	return &AuthHandler{
		store:       store,
		forgejoURL:  strings.TrimRight(forgejoURL, "/"),
		httpClient:  &http.Client{Timeout: 10 * time.Second},
		isProd:      isProd,
		oauthStates: NewForgejoStateStore(nil),
	}
}

// SetForgejoOAuth configures the Forgejo OAuth2 Authorization Code flow and
// wires the one-time flow state store onto the shared cache.
func (h *AuthHandler) SetForgejoOAuth(cfg ForgejoOAuthConfig, cache cachevalkey.Cache) {
	h.oauthCfg = cfg
	h.oauthStates = NewForgejoStateStore(cache)
}

func (h *AuthHandler) RegisterAuthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/employee/csrf", h.HandleGetCSRFToken)
	// Logout changes state, so it stays behind double-submit CSRF validation
	// to prevent cross-site forced logouts.
	mux.Handle("POST /api/v1/employee/auth/logout", CSRFProtectMiddleware(http.HandlerFunc(h.HandleLogout)))
	mux.Handle("GET /api/v1/employee/auth/session", SessionAuthMiddleware(h.store)(http.HandlerFunc(h.HandleGetSession)))

	// Forgejo-authenticated login endpoint (production & dev)
	mux.HandleFunc("POST /api/v1/employee/auth/forgejo/login", h.HandleForgejoLogin)

	// Forgejo OAuth2 Authorization Code flow (browser redirect based).
	mux.HandleFunc("GET "+forgejoOAuthLoginPath, h.HandleForgejoOAuthLogin)
	mux.HandleFunc("GET "+forgejoOAuthCallbackPath, h.HandleForgejoOAuthCallback)

	// Self-asserted login is strictly forbidden in production.
	// Only register self-asserted login in non-production development/test modes.
	if !h.isProd {
		mux.HandleFunc("POST /api/v1/employee/auth/login", h.HandleLogin)
	}
}

func (h *AuthHandler) HandleGetCSRFToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	token := GetCSRFCookie(r)
	if token == "" {
		var err error
		token, err = GenerateRandomToken(16)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "failed to generate csrf token"})
			return
		}
		SetCSRFCookie(w, token)
	}
	w.Header().Set("X-CSRF-Token", token)
	_ = json.NewEncoder(w).Encode(map[string]string{"csrf_token": token})
}

func (h *AuthHandler) HandleForgejoLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid request payload"})
		return
	}

	if req.Username == "" || req.Password == "" {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "username and password are required"})
		return
	}

	if h.forgejoURL == "" {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Forgejo identity provider is not configured"})
		return
	}

	// Verify credentials against Forgejo REST API (GET /api/v1/user with HTTP Basic Auth)
	reqURL := fmt.Sprintf("%s/api/v1/user", h.forgejoURL)
	forgejoReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, reqURL, nil)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "failed to create identity provider request"})
		return
	}
	forgejoReq.SetBasicAuth(req.Username, req.Password)

	resp, err := h.httpClient.Do(forgejoReq)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "failed to connect to Forgejo identity provider"})
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid Forgejo credentials"})
		return
	}

	var forgejoUser forgejoUserProfile
	if err := json.NewDecoder(resp.Body).Decode(&forgejoUser); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "failed to parse Forgejo identity response"})
		return
	}

	session, csrfToken, err := h.establishForgejoSession(w, r, &forgejoUser)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "failed to create employee session"})
		return
	}

	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":     "authenticated",
		"session":    session,
		"csrf_token": csrfToken,
	})
}

// establishForgejoSession creates the Valkey-backed employee session for an
// authenticated Forgejo identity, sets the opaque session cookies, and seeds
// the double-submit CSRF cookie.
func (h *AuthHandler) establishForgejoSession(w http.ResponseWriter, r *http.Request, profile *forgejoUserProfile) (*EmployeeSession, string, error) {
	// Forgejo's canonical field is `login`; older releases mirror it in
	// `username`. Normalize so credential and OAuth logins agree.
	if profile.UserName == "" {
		profile.UserName = profile.Login
	}

	employeeID := fmt.Sprintf("emp-%s", profile.UserName)
	role := "engineering"
	dept := "Engineering & Operations"
	name := profile.FullName
	if name == "" {
		name = profile.UserName
	}

	// The workforce directory is the system of record for employee roles.
	if ident, ok := lookupWorkforceIdentity(r.Context(), h.directory, profile.Email); ok {
		employeeID = ident.EmployeeID
		role = ident.Role
		if ident.Department != "" {
			dept = ident.Department
		}
		if profile.FullName == "" && ident.Name != "" {
			name = ident.Name
		}
	}
	// Forgejo site administrators are platform administrators.
	if profile.IsAdmin {
		role = "admin"
		if dept == "Engineering & Operations" {
			dept = "Executive Leadership"
		}
	}

	session, err := h.store.Create(employeeID, profile.Email, name, role, dept)
	if err != nil {
		return nil, "", err
	}

	http.SetCookie(w, &http.Cookie{
		Name:     "employee_session",
		Value:    session.SessionID,
		Path:     "/",
		HttpOnly: true,
		Secure:   h.isProd,
		SameSite: http.SameSiteLaxMode,
		Expires:  session.ExpiresAt,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     "__Host-employee-session",
		Value:    session.SessionID,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		Expires:  session.ExpiresAt,
	})

	csrfToken, _ := GenerateRandomToken(16)
	SetCSRFCookie(w, csrfToken)
	w.Header().Set("X-CSRF-Token", csrfToken)
	return session, csrfToken, nil
}

// HandleForgejoOAuthLogin redirects the browser to the Forgejo OAuth2
// authorization endpoint (Authorization Code flow), persisting a one-time
// state bound to the exact callback redirect URI.
func (h *AuthHandler) HandleForgejoOAuthLogin(w http.ResponseWriter, r *http.Request) {
	if !h.oauthCfg.Enabled() || h.forgejoURL == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Forgejo OAuth2 identity provider is not configured"})
		return
	}

	stateBytes := make([]byte, forgejoOAuthStateBytes)
	if _, err := crand.Read(stateBytes); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "failed to generate OAuth state"})
		return
	}
	state := hex.EncodeToString(stateBytes)

	redirectURI := h.oauthCfg.redirectURIFor(r)
	if h.oauthStates == nil {
		h.oauthStates = NewForgejoStateStore(nil)
	}
	if err := h.oauthStates.SaveState(r.Context(), state, &forgejoOAuthStateBinding{RedirectURI: redirectURI}, forgejoOAuthStateTTL); err != nil {
		slog.Error("failed to persist Forgejo OAuth state", "error", err)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "failed to initiate OAuth flow"})
		return
	}

	// Bind the one-time state to this browser with a short-lived cookie so
	// the callback is only accepted in the browser that initiated the flow
	// (login CSRF protection; the server-side state record alone cannot
	// prove which browser started the flow).
	setForgejoStateBindingCookie(w, state)
	http.Redirect(w, r, h.oauthCfg.authorizeURL(h.forgejoURL, redirectURI, state), http.StatusFound)
}

// HandleForgejoOAuthCallback completes the Forgejo OAuth2 Authorization Code
// flow: it validates and consumes the one-time state, exchanges the
// authorization code for an access token, resolves the Forgejo identity,
// establishes the employee session, and hands the browser back to the portal.
func (h *AuthHandler) HandleForgejoOAuthCallback(w http.ResponseWriter, r *http.Request) {
	if !h.oauthCfg.Enabled() || h.forgejoURL == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "Forgejo OAuth2 identity provider is not configured"})
		return
	}

	portalBase := h.portalRedirectBase()
	fail := func(code string) {
		q := url.Values{}
		q.Set("auth_error", code)
		http.Redirect(w, r, portalBase+"/?"+q.Encode(), http.StatusFound)
	}

	query := r.URL.Query()
	if query.Get("error") != "" {
		slog.Warn("Forgejo OAuth provider denied authorization", "provider_error", query.Get("error"))
		fail("provider_denied")
		return
	}

	state := query.Get("state")
	code := query.Get("code")
	if state == "" || code == "" {
		fail("missing_state_or_code")
		return
	}

	// Login CSRF protection: the callback must land in the same browser that
	// initiated the login. The state parameter has to match the short-lived
	// binding cookie set at the authorize redirect, otherwise an attacker
	// could authorize their own login and forward the unused callback URL to
	// a victim, logging the victim into the attacker's employee account.
	cookieState := forgejoStateBindingFromRequest(r)
	bound := cookieState != "" && subtle.ConstantTimeCompare([]byte(cookieState), []byte(state)) == 1
	clearForgejoStateBindingCookies(w)
	if !bound {
		slog.Warn("Forgejo OAuth callback state does not match browser binding cookie")
		fail("state_validation_failed")
		return
	}

	binding, ok := h.oauthStates.ConsumeState(r.Context(), state)
	if !ok || binding == nil {
		fail("state_validation_failed")
		return
	}

	accessToken, err := h.exchangeForgejoCode(r, code, binding.RedirectURI)
	if err != nil {
		slog.Warn("Forgejo OAuth code exchange failed", "error", err)
		fail("token_exchange_failed")
		return
	}

	profile, err := h.fetchForgejoUser(r, accessToken)
	if err != nil {
		slog.Warn("Forgejo OAuth identity resolution failed", "error", err)
		fail("identity_fetch_failed")
		return
	}

	if _, _, err := h.establishForgejoSession(w, r, profile); err != nil {
		slog.Error("failed to create employee session from Forgejo OAuth identity", "error", err)
		fail("session_creation_failed")
		return
	}

	http.Redirect(w, r, portalBase+"/?auth=forgejo_success", http.StatusFound)
}

func (h *AuthHandler) HandleLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if h.isProd {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error": "forbidden: self-asserted login is disabled in production; authenticate through Forgejo (/api/v1/employee/auth/forgejo/login)",
		})
		return
	}

	var req struct {
		EmployeeID string `json:"employee_id"`
		Email      string `json:"email"`
		Name       string `json:"name"`
		Role       string `json:"role"`
		Department string `json:"department"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid request payload"})
		return
	}

	if req.EmployeeID == "" || req.Role == "" {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "employee_id and role are required"})
		return
	}

	session, err := h.store.Create(req.EmployeeID, req.Email, req.Name, req.Role, req.Department)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "failed to create employee session"})
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     "employee_session",
		Value:    session.SessionID,
		Path:     "/",
		HttpOnly: true,
		Secure:   h.isProd,
		SameSite: http.SameSiteLaxMode,
		Expires:  session.ExpiresAt,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     "__Host-employee-session",
		Value:    session.SessionID,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		Expires:  session.ExpiresAt,
	})

	csrfToken, _ := GenerateRandomToken(16)
	SetCSRFCookie(w, csrfToken)
	w.Header().Set("X-CSRF-Token", csrfToken)

	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":     "authenticated",
		"session":    session,
		"csrf_token": csrfToken,
	})
}

func (h *AuthHandler) HandleLogout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	var token string
	if c, err := r.Cookie("__Host-employee-session"); err == nil && c.Value != "" {
		token = c.Value
	} else if c, err := r.Cookie("employee_session"); err == nil && c.Value != "" {
		token = c.Value
	}

	var employeeID string
	if sess := EmployeeFromContext(r.Context()); sess != nil && sess.EmployeeID != "" {
		employeeID = sess.EmployeeID
	} else if token != "" {
		if sess, ok := h.store.Get(token); ok && sess != nil {
			employeeID = sess.EmployeeID
		}
	}

	if token != "" {
		h.store.Delete(token)
	}

	if r.URL.Query().Get("all") == "true" && employeeID != "" {
		if _, err := h.store.PurgeEmployeeSessions(employeeID); err != nil {
			slog.Warn("failed to purge all employee sessions", "employee_id", employeeID, "error", err)
		}
	}

	http.SetCookie(w, &http.Cookie{
		Name:     "employee_session",
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   h.isProd,
		MaxAge:   -1,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     "__Host-employee-session",
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		MaxAge:   -1,
	})

	_ = json.NewEncoder(w).Encode(map[string]string{"status": "logged_out"})
}

func (h *AuthHandler) HandleGetSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	session := EmployeeFromContext(r.Context())
	if session == nil {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
		return
	}
	_ = json.NewEncoder(w).Encode(session)
}
