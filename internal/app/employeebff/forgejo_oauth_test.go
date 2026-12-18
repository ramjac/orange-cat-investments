package employeebff

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	cachevalkey "github.com/orange-cat-investments/oci/pkg/cache/valkey"
)

func TestForgejoOAuthConfigEnabled(t *testing.T) {
	if (ForgejoOAuthConfig{}).Enabled() {
		t.Fatal("expected empty config to be disabled")
	}
	if (ForgejoOAuthConfig{ClientID: "cid"}).Enabled() {
		t.Fatal("expected client ID alone to be disabled")
	}
	if !(ForgejoOAuthConfig{ClientID: "cid", ClientSecret: "sec"}).Enabled() {
		t.Fatal("expected full config to be enabled")
	}
}

func TestForgejoOAuthConfigAuthorizeURL(t *testing.T) {
	cfg := ForgejoOAuthConfig{ClientID: "oci-employee-portal", ClientSecret: "sec"}
	got := cfg.authorizeURL("https://forgejo.oci.local", "https://employee.oci.local/api/v1/employee/auth/forgejo/oidc/callback", "abc123")

	parsed, err := url.Parse(got)
	if err != nil {
		t.Fatalf("authorize URL unparseable: %v", err)
	}
	if parsed.Scheme+"://"+parsed.Host != "https://forgejo.oci.local" {
		t.Fatalf("unexpected authorize host: %s", parsed.Host)
	}
	if parsed.Path != "/login/oauth/authorize" {
		t.Fatalf("unexpected authorize path: %s", parsed.Path)
	}
	q := parsed.Query()
	if q.Get("client_id") != "oci-employee-portal" {
		t.Fatalf("missing client_id: %v", q)
	}
	if q.Get("response_type") != "code" {
		t.Fatalf("missing response_type=code: %v", q)
	}
	if q.Get("scope") != "read:user" {
		t.Fatalf("default scope should be read:user, got %q", q.Get("scope"))
	}
	if q.Get("state") != "abc123" {
		t.Fatalf("missing state: %v", q)
	}
	if q.Get("redirect_uri") != "https://employee.oci.local/api/v1/employee/auth/forgejo/oidc/callback" {
		t.Fatalf("missing redirect_uri: %v", q)
	}
}

// The authorize redirect is followed by the employee's browser, which cannot
// resolve the cluster-internal Forgejo service address, so the configured
// browser-facing origin must win over the internal URL for the redirect while
// token exchange and user API calls stay on the internal origin.
func TestForgejoOAuthConfigAuthorizeURLBrowserBase(t *testing.T) {
	internal := "http://forgejo-service.oci-internal.svc.cluster.local:3000"
	cfg := ForgejoOAuthConfig{
		ClientID:       "oci-employee-portal",
		ClientSecret:   "sec",
		BrowserBaseURL: "https://forgejo.oci.local/",
	}

	got := cfg.authorizeURL(internal, "https://employee.oci.local/api/v1/employee/auth/forgejo/oidc/callback", "abc123")
	parsed, err := url.Parse(got)
	if err != nil {
		t.Fatalf("authorize URL unparseable: %v", err)
	}
	if parsed.Scheme+"://"+parsed.Host != "https://forgejo.oci.local" {
		t.Fatalf("authorize redirect must target the browser-facing origin, got %s", parsed.Scheme+"://"+parsed.Host)
	}
	if parsed.Path != "/login/oauth/authorize" {
		t.Fatalf("unexpected authorize path: %s", parsed.Path)
	}

	// Server-side endpoints keep using the internal origin.
	if tok := cfg.tokenEndpoint(internal); tok != internal+"/login/oauth/access_token" {
		t.Fatalf("token endpoint must stay internal, got %s", tok)
	}
	if usr := cfg.userEndpoint(internal); usr != internal+"/api/v1/user" {
		t.Fatalf("user endpoint must stay internal, got %s", usr)
	}

	// Without a browser-facing origin the internal URL is the fallback.
	fallback := ForgejoOAuthConfig{ClientID: "oci-employee-portal", ClientSecret: "sec"}
	got = fallback.authorizeURL(internal, "https://employee.oci.local/cb", "abc123")
	if !strings.HasPrefix(got, internal+"/login/oauth/authorize?") {
		t.Fatalf("expected fallback to internal origin, got %s", got)
	}
}

func TestHandleForgejoOAuthLoginRedirectsToBrowserBase(t *testing.T) {
	handler := NewAuthHandler(NewSessionStore(), "http://forgejo-service.oci-internal.svc.cluster.local:3000", true)
	handler.SetForgejoOAuth(ForgejoOAuthConfig{
		ClientID:         "oci-employee-portal",
		ClientSecret:     "s3cret",
		PublicURL:        "https://employee.oci.local",
		BrowserBaseURL:   "https://forgejo.oci.local",
	}, cachevalkey.NewMemoryCache())

	req := httptest.NewRequest("GET", forgejoOAuthLoginPath, nil)
	rec := httptest.NewRecorder()
	handler.HandleForgejoOAuthLogin(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("login redirect = %d, want 302", rec.Code)
	}
	loc := rec.Header().Get("Location")
	parsed, err := url.Parse(loc)
	if err != nil {
		t.Fatalf("Location unparseable: %v", err)
	}
	if parsed.Scheme+"://"+parsed.Host != "https://forgejo.oci.local" {
		t.Fatalf("login must redirect the browser to the public Forgejo origin, got %s", loc)
	}
}

func TestForgejoOAuthConfigRedirectURIFor(t *testing.T) {
	cfg := ForgejoOAuthConfig{PublicURL: "https://employee.oci.local/"}
	req := httptest.NewRequest("GET", forgejoOAuthLoginPath, nil)
	if got := cfg.redirectURIFor(req); got != "https://employee.oci.local"+forgejoOAuthCallbackPath {
		t.Fatalf("PublicURL-derived redirect URI = %q", got)
	}

	derived := ForgejoOAuthConfig{}
	fwdReq := httptest.NewRequest("GET", forgejoOAuthLoginPath, nil)
	fwdReq.Header.Set("X-Forwarded-Proto", "https")
	fwdReq.Header.Set("X-Forwarded-Host", "employee.oci.local")
	if got := derived.redirectURIFor(fwdReq); got != "https://employee.oci.local"+forgejoOAuthCallbackPath {
		t.Fatalf("forwarded-header-derived redirect URI = %q", got)
	}
}

func TestForgejoStateStoreRoundTripAndOneTimeUse(t *testing.T) {
	store := NewForgejoStateStore(cachevalkey.NewMemoryCache())
	ctx := context.Background()

	binding := &forgejoOAuthStateBinding{RedirectURI: "https://employee.oci.local/cb"}
	if err := store.SaveState(ctx, "state-1", binding, time.Minute); err != nil {
		t.Fatalf("SaveState failed: %v", err)
	}

	got, ok := store.ConsumeState(ctx, "state-1")
	if !ok {
		t.Fatal("expected state to be consumable")
	}
	if got.RedirectURI != binding.RedirectURI {
		t.Fatalf("binding redirect URI = %q, want %q", got.RedirectURI, binding.RedirectURI)
	}

	if _, ok := store.ConsumeState(ctx, "state-1"); ok {
		t.Fatal("state must be single-use; second consume should fail")
	}
	if _, ok := store.ConsumeState(ctx, "never-saved"); ok {
		t.Fatal("unknown state should not validate")
	}
}

func TestForgejoStateStoreExpiry(t *testing.T) {
	store := NewForgejoStateStore(cachevalkey.NewMemoryCache())
	ctx := context.Background()

	if err := store.SaveState(ctx, "short-lived", &forgejoOAuthStateBinding{}, time.Nanosecond); err != nil {
		t.Fatalf("SaveState failed: %v", err)
	}
	time.Sleep(5 * time.Millisecond)

	if _, ok := store.ConsumeState(ctx, "short-lived"); ok {
		t.Fatal("expired state should not validate")
	}
}

func TestHandleForgejoOAuthLoginUnconfigured(t *testing.T) {
	handler := NewAuthHandler(NewSessionStore(), "https://forgejo.oci.local", true)
	req := httptest.NewRequest("GET", forgejoOAuthLoginPath, nil)
	rec := httptest.NewRecorder()

	handler.HandleForgejoOAuthLogin(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when OAuth unconfigured, got %d", rec.Code)
	}
}

func TestHandleForgejoOAuthLoginRedirectsAndPersistsState(t *testing.T) {
	store := NewSessionStore()
	handler := NewAuthHandler(store, "https://forgejo.oci.local", true)
	handler.SetForgejoOAuth(ForgejoOAuthConfig{
		ClientID:     "oci-employee-portal",
		ClientSecret: "s3cret",
		PublicURL:    "https://employee.oci.local",
	}, cachevalkey.NewMemoryCache())

	req := httptest.NewRequest("GET", forgejoOAuthLoginPath, nil)
	rec := httptest.NewRecorder()
	handler.HandleForgejoOAuthLogin(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302 redirect, got %d", rec.Code)
	}
	location := rec.Header().Get("Location")
	parsed, err := url.Parse(location)
	if err != nil {
		t.Fatalf("Location unparseable: %v", err)
	}
	if parsed.Path != "/login/oauth/authorize" {
		t.Fatalf("unexpected authorize path: %s", parsed.Path)
	}
	state := parsed.Query().Get("state")
	if state == "" {
		t.Fatal("missing state parameter in authorize redirect")
	}

	if _, ok := handler.oauthStates.ConsumeState(req.Context(), state); !ok {
		t.Fatal("login handler should persist a consumable one-time state")
	}
}

// newMockForgejo starts a fake Forgejo OAuth2 + user API server.
func newMockForgejo(t *testing.T, tokenResponse string, tokenStatus int, userResponse string, userStatus int, expectBasicAuth bool) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		if expectBasicAuth {
			cid, csec, ok := r.BasicAuth()
			if !ok || cid != "oci-employee-portal" || csec != "s3cret" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		if err := r.ParseForm(); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.FormValue("grant_type") != "authorization_code" || r.FormValue("code") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(tokenStatus)
		_, _ = w.Write([]byte(tokenResponse))
	})
	mux.HandleFunc("/api/v1/user", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got == "" || !strings.HasPrefix(got, "token ") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(userStatus)
		_, _ = w.Write([]byte(userResponse))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func startOAuthFlow(t *testing.T, handler *AuthHandler) (state string, redirectURI string) {
	t.Helper()
	req := httptest.NewRequest("GET", forgejoOAuthLoginPath, nil)
	rec := httptest.NewRecorder()
	handler.HandleForgejoOAuthLogin(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("login redirect = %d, want 302", rec.Code)
	}
	parsed, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("Location unparseable: %v", err)
	}
	state = parsed.Query().Get("state")
	redirectURI = parsed.Query().Get("redirect_uri")
	if state == "" || redirectURI == "" {
		t.Fatal("login redirect missing state or redirect_uri")
	}
	var binding *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == forgejoOAuthStateCookieName {
			binding = c
		}
	}
	if binding == nil || binding.Value != state {
		t.Fatal("login must bind the OAuth state to a browser cookie")
	}
	if !binding.HttpOnly || binding.SameSite != http.SameSiteLaxMode || binding.MaxAge <= 0 {
		t.Fatalf("binding cookie must be HttpOnly, SameSite=Lax and short-lived: %+v", binding)
	}
	return state, redirectURI
}

// forgejoBindingCookie builds the browser state-binding cookie for a state
// issued by startOAuthFlow (the cookie value equals the state).
func forgejoBindingCookie(state string) *http.Cookie {
	return &http.Cookie{Name: forgejoOAuthStateCookieName, Value: state}
}

func TestHandleForgejoOAuthCallbackHappyPath(t *testing.T) {
	forgejo := newMockForgejo(t,
		`{"access_token":"forgejo-at-123","token_type":"bearer"}`, http.StatusOK,
		`{"id":7,"login":"elise","username":"elise","email":"elise.dev@oci.local","full_name":"Elise Dev","is_admin":false}`, http.StatusOK,
		true)

	store := NewSessionStore()
	handler := NewAuthHandler(store, forgejo.URL, true)
	handler.SetForgejoOAuth(ForgejoOAuthConfig{
		ClientID:     "oci-employee-portal",
		ClientSecret: "s3cret",
		PublicURL:    "https://employee.oci.local",
	}, cachevalkey.NewMemoryCache())

	state, _ := startOAuthFlow(t, handler)

	req := httptest.NewRequest("GET", forgejoOAuthCallbackPath+"?code=auth-code-1&state="+url.QueryEscape(state), nil)
	req.AddCookie(forgejoBindingCookie(state))
	rec := httptest.NewRecorder()
	handler.HandleForgejoOAuthCallback(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("callback redirect = %d, want 302", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "https://employee.oci.local/?auth=forgejo_success" {
		t.Fatalf("unexpected success redirect: %s", loc)
	}

	var sessionCookie, csrfCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		switch c.Name {
		case "employee_session":
			sessionCookie = c
		case "employee_csrf_token":
			csrfCookie = c
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" {
		t.Fatal("missing employee_session cookie")
	}
	if !sessionCookie.Secure {
		t.Fatal("employee_session cookie must be Secure in production")
	}
	if csrfCookie == nil || csrfCookie.Value == "" {
		t.Fatal("missing employee_csrf_token cookie")
	}
	if csrfCookie.HttpOnly {
		t.Fatal("CSRF cookie must be readable by portal JS (HttpOnly=false)")
	}

	sess, ok := store.Get(sessionCookie.Value)
	if !ok || sess == nil {
		t.Fatal("session not found in store after OAuth callback")
	}
	if sess.EmployeeID != "emp-elise" {
		t.Fatalf("employee ID = %q, want emp-elise", sess.EmployeeID)
	}
	if sess.Role != "engineering" {
		t.Fatalf("role = %q, want engineering", sess.Role)
	}
	if sess.Name != "Elise Dev" {
		t.Fatalf("name = %q, want Elise Dev", sess.Name)
	}
}

// TestHandleForgejoOAuthCallbackLoginOnlyIdentity covers the canonical
// Forgejo API shape: the user object marshals the account name as `login`
// (`username` is only a backward-compat mirror field). The callback must
// resolve the identity from `login` even when the compat field is absent.
func TestHandleForgejoOAuthCallbackLoginOnlyIdentity(t *testing.T) {
	forgejo := newMockForgejo(t,
		`{"access_token":"forgejo-at-login","token_type":"bearer"}`, http.StatusOK,
		`{"id":9,"login":"marcus","email":"marcus.dev@oci.local","full_name":"Marcus Dev","is_admin":false}`, http.StatusOK,
		true)

	store := NewSessionStore()
	handler := NewAuthHandler(store, forgejo.URL, true)
	handler.SetForgejoOAuth(ForgejoOAuthConfig{
		ClientID:     "oci-employee-portal",
		ClientSecret: "s3cret",
		PublicURL:    "https://employee.oci.local",
	}, cachevalkey.NewMemoryCache())

	state, _ := startOAuthFlow(t, handler)

	req := httptest.NewRequest("GET", forgejoOAuthCallbackPath+"?code=auth-code-login-only&state="+url.QueryEscape(state), nil)
	req.AddCookie(forgejoBindingCookie(state))
	rec := httptest.NewRecorder()
	handler.HandleForgejoOAuthCallback(rec, req)

	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "https://employee.oci.local/?auth=forgejo_success" {
		t.Fatalf("expected success redirect, got %d %s", rec.Code, rec.Header().Get("Location"))
	}
	var sessionCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "employee_session" {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatal("missing employee_session cookie")
	}
	sess, ok := store.Get(sessionCookie.Value)
	if !ok || sess.EmployeeID != "emp-marcus" {
		t.Fatalf("identity should resolve from the login field, got %+v", sess)
	}
}

func TestHandleForgejoOAuthCallbackFormEncodedToken(t *testing.T) {
	forgejo := newMockForgejo(t,
		`access_token=forgejo-at-form&token_type=bearer`, http.StatusOK,
		`{"id":8,"login":"frank","username":"frank","email":"frank.ops@oci.local","full_name":"Frank Operations","is_admin":true}`, http.StatusOK,
		true)

	store := NewSessionStore()
	handler := NewAuthHandler(store, forgejo.URL, true)
	handler.SetForgejoOAuth(ForgejoOAuthConfig{
		ClientID:     "oci-employee-portal",
		ClientSecret: "s3cret",
		PublicURL:    "https://employee.oci.local",
	}, cachevalkey.NewMemoryCache())

	state, _ := startOAuthFlow(t, handler)

	req := httptest.NewRequest("GET", forgejoOAuthCallbackPath+"?code=auth-code-2&state="+url.QueryEscape(state), nil)
	req.AddCookie(forgejoBindingCookie(state))
	rec := httptest.NewRecorder()
	handler.HandleForgejoOAuthCallback(rec, req)

	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "https://employee.oci.local/?auth=forgejo_success" {
		t.Fatalf("expected success redirect, got %d %s", rec.Code, rec.Header().Get("Location"))
	}

	var sessionCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "employee_session" {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatal("missing employee_session cookie")
	}
	sess, ok := store.Get(sessionCookie.Value)
	if !ok || sess.Role != "admin" {
		t.Fatalf("admin identity should map to admin role, got %+v", sess)
	}
}

func TestHandleForgejoOAuthCallbackInvalidState(t *testing.T) {
	forgejo := newMockForgejo(t, `{"access_token":"x"}`, http.StatusOK, `{}`, http.StatusOK, false)

	handler := NewAuthHandler(NewSessionStore(), forgejo.URL, true)
	handler.SetForgejoOAuth(ForgejoOAuthConfig{
		ClientID:     "oci-employee-portal",
		ClientSecret: "s3cret",
		PublicURL:    "https://employee.oci.local",
	}, cachevalkey.NewMemoryCache())

	req := httptest.NewRequest("GET", forgejoOAuthCallbackPath+"?code=auth-code-3&state=forged-state", nil)
	rec := httptest.NewRecorder()
	handler.HandleForgejoOAuthCallback(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("expected redirect, got %d", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "auth_error=state_validation_failed") {
		t.Fatalf("expected state_validation_failed redirect, got %s", loc)
	}
}

func TestHandleForgejoOAuthCallbackStateReplay(t *testing.T) {
	forgejo := newMockForgejo(t,
		`{"access_token":"forgejo-at-123"}`, http.StatusOK,
		`{"id":7,"login":"elise","username":"elise","email":"elise.dev@oci.local","full_name":"Elise Dev","is_admin":false}`, http.StatusOK,
		true)

	handler := NewAuthHandler(NewSessionStore(), forgejo.URL, true)
	handler.SetForgejoOAuth(ForgejoOAuthConfig{
		ClientID:     "oci-employee-portal",
		ClientSecret: "s3cret",
		PublicURL:    "https://employee.oci.local",
	}, cachevalkey.NewMemoryCache())

	state, _ := startOAuthFlow(t, handler)

	first := httptest.NewRequest("GET", forgejoOAuthCallbackPath+"?code=code-a&state="+url.QueryEscape(state), nil)
	first.AddCookie(forgejoBindingCookie(state))
	firstRec := httptest.NewRecorder()
	handler.HandleForgejoOAuthCallback(firstRec, first)
	if firstRec.Code != http.StatusFound || !strings.Contains(firstRec.Header().Get("Location"), "auth=forgejo_success") {
		t.Fatalf("first callback should succeed, got %d %s", firstRec.Code, firstRec.Header().Get("Location"))
	}

	replay := httptest.NewRequest("GET", forgejoOAuthCallbackPath+"?code=code-b&state="+url.QueryEscape(state), nil)
	replay.AddCookie(forgejoBindingCookie(state))
	replayRec := httptest.NewRecorder()
	handler.HandleForgejoOAuthCallback(replayRec, replay)
	if loc := replayRec.Header().Get("Location"); !strings.Contains(loc, "auth_error=state_validation_failed") {
		t.Fatalf("replayed state must be rejected, got %d %s", replayRec.Code, loc)
	}
}

// TestHandleForgejoOAuthCallbackRejectsCrossBrowserState covers the login
// CSRF attack: an attacker authorizes their own Forgejo login and forwards
// the unused callback URL to a victim. The state is valid server-side, but
// without the browser-bound state cookie the callback must be rejected so
// the victim never lands in the attacker's employee session.
func TestHandleForgejoOAuthCallbackRejectsCrossBrowserState(t *testing.T) {
	forgejo := newMockForgejo(t,
		`{"access_token":"forgejo-at-123"}`, http.StatusOK,
		`{"id":7,"login":"elise","username":"elise","email":"elise.dev@oci.local","full_name":"Elise Dev","is_admin":false}`, http.StatusOK,
		true)

	store := NewSessionStore()
	handler := NewAuthHandler(store, forgejo.URL, true)
	handler.SetForgejoOAuth(ForgejoOAuthConfig{
		ClientID:     "oci-employee-portal",
		ClientSecret: "s3cret",
		PublicURL:    "https://employee.oci.local",
	}, cachevalkey.NewMemoryCache())

	// The attacker's browser initiates the flow: the state goes live in the
	// server-side store, bound to the attacker's cookie only.
	state, _ := startOAuthFlow(t, handler)
	query := "code=attacker-auth-code&state=" + url.QueryEscape(state)

	// The victim's browser visits the planted callback URL carrying its own,
	// unrelated binding cookie: rejected before any code exchange.
	victimReq := httptest.NewRequest("GET", forgejoOAuthCallbackPath+"?"+query, nil)
	victimReq.AddCookie(&http.Cookie{Name: forgejoOAuthStateCookieName, Value: "unrelated-victim-cookie"})
	victimRec := httptest.NewRecorder()
	handler.HandleForgejoOAuthCallback(victimRec, victimReq)
	if loc := victimRec.Header().Get("Location"); !strings.Contains(loc, "auth_error=state_validation_failed") {
		t.Fatalf("cross-browser callback must be rejected, got %d %s", victimRec.Code, loc)
	}
	for _, c := range victimRec.Result().Cookies() {
		if c.Name == "employee_session" && c.Value != "" {
			t.Fatal("victim must not receive an employee session")
		}
	}

	// The same callback URL with no binding cookie at all is rejected too.
	noCookieRec := httptest.NewRecorder()
	handler.HandleForgejoOAuthCallback(noCookieRec, httptest.NewRequest("GET", forgejoOAuthCallbackPath+"?"+query, nil))
	if loc := noCookieRec.Header().Get("Location"); !strings.Contains(loc, "auth_error=state_validation_failed") {
		t.Fatalf("callback without binding cookie must be rejected, got %d %s", noCookieRec.Code, loc)
	}
}

func TestHandleForgejoOAuthCallbackMissingParams(t *testing.T) {
	handler := NewAuthHandler(NewSessionStore(), "https://forgejo.oci.local", true)
	handler.SetForgejoOAuth(ForgejoOAuthConfig{
		ClientID:     "oci-employee-portal",
		ClientSecret: "s3cret",
		PublicURL:    "https://employee.oci.local",
	}, cachevalkey.NewMemoryCache())

	req := httptest.NewRequest("GET", forgejoOAuthCallbackPath, nil)
	rec := httptest.NewRecorder()
	handler.HandleForgejoOAuthCallback(rec, req)

	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "auth_error=missing_state_or_code") {
		t.Fatalf("expected missing_state_or_code redirect, got %d %s", rec.Code, loc)
	}
}

func TestHandleForgejoOAuthCallbackProviderDenied(t *testing.T) {
	handler := NewAuthHandler(NewSessionStore(), "https://forgejo.oci.local", true)
	handler.SetForgejoOAuth(ForgejoOAuthConfig{
		ClientID:     "oci-employee-portal",
		ClientSecret: "s3cret",
		PublicURL:    "https://employee.oci.local",
	}, cachevalkey.NewMemoryCache())

	req := httptest.NewRequest("GET", forgejoOAuthCallbackPath+"?error=access_denied&state=x", nil)
	rec := httptest.NewRecorder()
	handler.HandleForgejoOAuthCallback(rec, req)

	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "auth_error=provider_denied") {
		t.Fatalf("expected provider_denied redirect, got %d %s", rec.Code, loc)
	}
}

func TestHandleForgejoOAuthCallbackTokenExchangeFailure(t *testing.T) {
	forgejo := newMockForgejo(t, `{"error":"invalid_grant"}`, http.StatusBadRequest, `{}`, http.StatusOK, true)

	handler := NewAuthHandler(NewSessionStore(), forgejo.URL, true)
	handler.SetForgejoOAuth(ForgejoOAuthConfig{
		ClientID:     "oci-employee-portal",
		ClientSecret: "s3cret",
		PublicURL:    "https://employee.oci.local",
	}, cachevalkey.NewMemoryCache())

	state, _ := startOAuthFlow(t, handler)

	req := httptest.NewRequest("GET", forgejoOAuthCallbackPath+"?code=bad-code&state="+url.QueryEscape(state), nil)
	req.AddCookie(forgejoBindingCookie(state))
	rec := httptest.NewRecorder()
	handler.HandleForgejoOAuthCallback(rec, req)

	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "auth_error=token_exchange_failed") {
		t.Fatalf("expected token_exchange_failed redirect, got %d %s", rec.Code, loc)
	}
}

func TestHandleForgejoOAuthCallbackIdentityFetchFailure(t *testing.T) {
	forgejo := newMockForgejo(t,
		`{"access_token":"forgejo-at-123"}`, http.StatusOK,
		`{"message":"empty response"}`, http.StatusUnauthorized, true)

	handler := NewAuthHandler(NewSessionStore(), forgejo.URL, true)
	handler.SetForgejoOAuth(ForgejoOAuthConfig{
		ClientID:     "oci-employee-portal",
		ClientSecret: "s3cret",
		PublicURL:    "https://employee.oci.local",
	}, cachevalkey.NewMemoryCache())

	state, _ := startOAuthFlow(t, handler)

	req := httptest.NewRequest("GET", forgejoOAuthCallbackPath+"?code=auth-code-4&state="+url.QueryEscape(state), nil)
	req.AddCookie(forgejoBindingCookie(state))
	rec := httptest.NewRecorder()
	handler.HandleForgejoOAuthCallback(rec, req)

	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "auth_error=identity_fetch_failed") {
		t.Fatalf("expected identity_fetch_failed redirect, got %d %s", rec.Code, loc)
	}
}

func TestHandleForgejoOAuthCallbackUnconfigured(t *testing.T) {
	handler := NewAuthHandler(NewSessionStore(), "", true)
	req := httptest.NewRequest("GET", forgejoOAuthCallbackPath+"?code=x&state=y", nil)
	rec := httptest.NewRecorder()

	handler.HandleForgejoOAuthCallback(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when unconfigured, got %d", rec.Code)
	}
}

func TestEstablishForgejoSessionSeedsCSRFCookie(t *testing.T) {
	store := NewSessionStore()
	handler := NewAuthHandler(store, "https://forgejo.oci.local", false)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/employee/auth/forgejo/login", strings.NewReader(`{}`))
	profile := &forgejoUserProfile{ID: 1, UserName: "marcus", Email: "marcus@oci.local", FullName: "Marcus Dev", IsAdmin: false}
	session, csrfToken, err := handler.establishForgejoSession(rec, req, profile)
	if err != nil {
		t.Fatalf("establishForgejoSession failed: %v", err)
	}
	if session.EmployeeID != "emp-marcus" {
		t.Fatalf("employee ID = %q", session.EmployeeID)
	}
	if csrfToken == "" {
		t.Fatal("CSRF token not issued")
	}
	if rec.Header().Get("X-CSRF-Token") != csrfToken {
		t.Fatal("X-CSRF-Token response header not set")
	}

	var csrfCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "employee_csrf_token" {
			csrfCookie = c
		}
	}
	if csrfCookie == nil || csrfCookie.Value != csrfToken {
		t.Fatal("double-submit CSRF cookie not seeded with matching value")
	}
	if csrfCookie.HttpOnly {
		t.Fatal("CSRF cookie must be JS-readable")
	}

	stored, ok := store.Get(session.SessionID)
	if !ok || stored.Role != "engineering" {
		t.Fatalf("session not stored correctly: %+v", stored)
	}
}

func TestCSRFProtectMiddlewareDoubleSubmit(t *testing.T) {
	nextCalled := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
		w.WriteHeader(http.StatusOK)
	})
	protected := CSRFProtectMiddleware(next)

	t.Run("POST without CSRF header is rejected", func(t *testing.T) {
		nextCalled = false
		req := httptest.NewRequest("POST", "/api/v1/workforce/vhr", nil)
		req.AddCookie(&http.Cookie{Name: "employee_csrf_token", Value: "cookie-token"})
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || nextCalled {
			t.Fatalf("expected 403 without header, got %d (next called: %v)", rec.Code, nextCalled)
		}
	})

	t.Run("POST with mismatched header is rejected", func(t *testing.T) {
		nextCalled = false
		req := httptest.NewRequest("POST", "/api/v1/workforce/vhr", nil)
		req.AddCookie(&http.Cookie{Name: "employee_csrf_token", Value: "cookie-token"})
		req.Header.Set("X-CSRF-Token", "attacker-token")
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || nextCalled {
			t.Fatalf("expected 403 on mismatch, got %d", rec.Code)
		}
	})

	t.Run("POST without CSRF cookie is rejected", func(t *testing.T) {
		nextCalled = false
		req := httptest.NewRequest("POST", "/api/v1/workforce/vhr", nil)
		req.Header.Set("X-CSRF-Token", "cookie-token")
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || nextCalled {
			t.Fatalf("expected 403 without cookie, got %d", rec.Code)
		}
	})

	t.Run("POST with matching double-submit passes", func(t *testing.T) {
		nextCalled = false
		req := httptest.NewRequest("POST", "/api/v1/workforce/vhr", nil)
		req.AddCookie(&http.Cookie{Name: "employee_csrf_token", Value: "cookie-token"})
		req.Header.Set("X-CSRF-Token", "cookie-token")
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !nextCalled {
			t.Fatalf("expected pass-through, got %d", rec.Code)
		}
	})

	t.Run("GET is not CSRF-checked", func(t *testing.T) {
		nextCalled = false
		req := httptest.NewRequest("GET", "/api/v1/workforce/vhr", nil)
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !nextCalled {
			t.Fatalf("expected GET pass-through, got %d", rec.Code)
		}
	})
}

func TestRegisterAuthRoutesIncludesOAuthEndpoints(t *testing.T) {
	handler := NewAuthHandler(NewSessionStore(), "https://forgejo.oci.local", true)
	handler.SetForgejoOAuth(ForgejoOAuthConfig{ClientID: "cid", ClientSecret: "sec"}, nil)

	mux := http.NewServeMux()
	handler.RegisterAuthRoutes(mux)

	for _, path := range []string{forgejoOAuthLoginPath, forgejoOAuthCallbackPath} {
		req := httptest.NewRequest("GET", path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code == http.StatusNotFound {
			t.Fatalf("route %s not registered", path)
		}
	}
}

func TestEstablishForgejoSessionProdCookiesAreSecure(t *testing.T) {
	store := NewSessionStore()
	handler := NewAuthHandler(store, "https://forgejo.oci.local", true)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/employee/auth/forgejo/login", nil)
	_, _, err := handler.establishForgejoSession(rec, req, &forgejoUserProfile{
		UserName: "elise",
		Email:    "elise@oci.local",
		FullName: "Elise Dev",
	})
	if err != nil {
		t.Fatalf("establishForgejoSession failed: %v", err)
	}

	var devCookie, hostCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		switch c.Name {
		case "employee_session":
			devCookie = c
		case "__Host-employee-session":
			hostCookie = c
		}
	}
	if devCookie == nil || !devCookie.Secure {
		t.Fatalf("employee_session cookie must be Secure in production, got %+v", devCookie)
	}
	if hostCookie == nil || !hostCookie.Secure {
		t.Fatalf("__Host-employee-session cookie must be Secure, got %+v", hostCookie)
	}

	// Self-asserted login must not be registered in production.
	mux := http.NewServeMux()
	handler.RegisterAuthRoutes(mux)
	loginRec := httptest.NewRecorder()
	mux.ServeHTTP(loginRec, httptest.NewRequest("POST", "/api/v1/employee/auth/login", nil))
	if loginRec.Code == http.StatusOK {
		t.Fatalf("self-asserted login must not succeed in production, got %d", loginRec.Code)
	}
}

func TestLogoutRequiresCSRFAndClearsSecureCookies(t *testing.T) {
	store := NewSessionStore()
	sess, err := store.Create("emp-elise", "elise@oci.local", "Elise Dev", "engineering", "Engineering")
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}
	handler := NewAuthHandler(store, "https://forgejo.oci.local", true)
	mux := http.NewServeMux()
	handler.RegisterAuthRoutes(mux)

	// Without CSRF header -> 403 and session remains active.
	reqNoCSRF := httptest.NewRequest("POST", "/api/v1/employee/auth/logout", nil)
	reqNoCSRF.AddCookie(&http.Cookie{Name: "__Host-employee-session", Value: sess.SessionID})
	recNoCSRF := httptest.NewRecorder()
	mux.ServeHTTP(recNoCSRF, reqNoCSRF)
	if recNoCSRF.Code != http.StatusForbidden {
		t.Fatalf("logout without CSRF = %d, want 403", recNoCSRF.Code)
	}
	if _, ok := store.Get(sess.SessionID); !ok {
		t.Fatal("session should not be deleted when CSRF check fails")
	}

	// With matching double-submit CSRF -> 200, session deleted, Secure clear cookies emitted.
	req := httptest.NewRequest("POST", "/api/v1/employee/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: "__Host-employee-session", Value: sess.SessionID})
	req.AddCookie(&http.Cookie{Name: "employee_csrf_token", Value: "logout-csrf-token"})
	req.Header.Set("X-CSRF-Token", "logout-csrf-token")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("logout with CSRF = %d, want 200", rec.Code)
	}
	if _, ok := store.Get(sess.SessionID); ok {
		t.Fatal("session should be deleted after logout")
	}

	var clearedHost, clearedLegacy bool
	for _, c := range rec.Result().Cookies() {
		if c.Name == "__Host-employee-session" && c.MaxAge == -1 && c.Secure {
			clearedHost = true
		}
		if c.Name == "employee_session" && c.MaxAge == -1 && c.Secure {
			clearedLegacy = true
		}
	}
	if !clearedHost || !clearedLegacy {
		t.Fatalf("expected Secure MaxAge=-1 clear cookies for both session cookies (host=%v legacy=%v)", clearedHost, clearedLegacy)
	}
}
