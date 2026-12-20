package customerbff

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	sessionvalkey "github.com/orange-cat-investments/oci/pkg/session/valkey"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeZitadel is a minimal stand-in for the ZITADEL OIDC provider used to
// exercise the Authorization Code + PKCE exchange end to end. It records the
// token request form fields so tests can assert the PKCE verifier and
// redirect URI byte-match the authorize request.
type fakeZitadel struct {
	server         *httptest.Server
	clientID       string
	clientSecret   string
	expectedSub    string
	expectedUN     string
	tokenForm      url.Values
	tokenAuthOK    bool
	userinfoCalls  int
	requireBearer  string
	tokenStatus    int
	userinfoStatus int
}

func newFakeZitadel(t *testing.T) *fakeZitadel {
	t.Helper()
	f := &fakeZitadel{
		clientID:      "oci-customer-portal",
		clientSecret:  "test-client-secret",
		expectedSub:   "018e0000-0000-7000-8000-000000000099",
		expectedUN:    "018e0000-0000-7000-8000-000000000099",
		tokenAuthOK:   true,
		requireBearer: "fake-access-token",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/v2/token", func(w http.ResponseWriter, r *http.Request) {
		if f.tokenStatus != 0 {
			w.WriteHeader(f.tokenStatus)
			return
		}
		user, pass, ok := r.BasicAuth()
		if !ok || user != f.clientID || pass != f.clientSecret {
			f.tokenAuthOK = false
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = r.ParseForm()
		f.tokenForm = url.Values(r.PostForm)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "fake-access-token",
			"token_type":    "Bearer",
			"expires_in":    3600,
			"id_token":      "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJmYWtlIn0.fake-signature",
			"refresh_token": "fake-refresh-token",
		})
	})
	mux.HandleFunc("/oidc/v1/userinfo", func(w http.ResponseWriter, r *http.Request) {
		if f.userinfoStatus != 0 {
			w.WriteHeader(f.userinfoStatus)
			return
		}
		f.userinfoCalls++
		if got := r.Header.Get("Authorization"); got != "Bearer "+f.requireBearer {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"sub":                f.expectedSub,
			"email":              "arthur@oci.local",
			"name":               "Arthur Pendelton",
			"preferred_username": f.expectedUN,
			"email_verified":     true,
		})
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func setupOIDCTestBFF(t *testing.T, issuer string) (*CustomerBFF, *http.ServeMux, oidcStore, oidcStore) {
	t.Helper()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	bff := NewCustomerBFF(newMockCustomerBLLClient(), logger)
	bff.SetSessionStore(sessionvalkey.NewMemoryCustomerSessionStore())
	states := NewMemoryOIDCStore()
	tokens := NewMemoryOIDCStore()
	bff.SetOIDCStores(states, tokens)
	bff.SetOIDCConfig(OIDCConfig{
		Issuer:       issuer,
		ClientID:     "oci-customer-portal",
		ClientSecret: "test-client-secret",
		PublicURL:    "https://customer.oci.local",
	})
	mux := http.NewServeMux()
	bff.RegisterRoutes(mux)
	return bff, mux, states, tokens
}

func TestOIDCLoginRedirectsToZitadelWithStateAndPKCE(t *testing.T) {
	_, mux, states, _ := setupOIDCTestBFF(t, "https://auth.oci.local")

	req := httptest.NewRequest(http.MethodGet, oidcLoginPath, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	require.Equal(t, http.StatusFound, rec.Code)
	loc := rec.Header().Get("Location")
	require.NotEmpty(t, loc)
	parsed, err := url.Parse(loc)
	require.NoError(t, err)
	assert.Equal(t, "https://auth.oci.local/oauth/v2/authorize", parsed.Scheme+"://"+parsed.Host+parsed.Path)

	q := parsed.Query()
	assert.Equal(t, "oci-customer-portal", q.Get("client_id"))
	assert.Equal(t, "code", q.Get("response_type"))
	assert.Equal(t, "https://customer.oci.local"+oidcCallbackPath, q.Get("redirect_uri"))
	assert.Contains(t, q.Get("scope"), "openid")
	assert.Equal(t, "S256", q.Get("code_challenge_method"))
	assert.NotEmpty(t, q.Get("code_challenge"))

	state := q.Get("state")
	require.NotEmpty(t, state)

	// The state must be persisted with the PKCE verifier and the exact
	// redirect URI for the callback to consume.
	binding, ok := states.ConsumeState(context.Background(), state)
	require.True(t, ok)
	assert.NotEmpty(t, binding.CodeVerifier)
	assert.GreaterOrEqual(t, len(binding.CodeVerifier), 43)
	assert.Equal(t, "https://customer.oci.local"+oidcCallbackPath, binding.RedirectURI)

	// State is single-use.
	_, ok = states.ConsumeState(context.Background(), state)
	assert.False(t, ok)
}

// TestOIDCBackchannelSplitsBrowserAndServerURLs pins the issuer split that
// the BFF NetworkPolicy requires: the browser-facing endpoints (authorize,
// end_session) keep the public issuer, while the server-side token and
// userinfo calls use the in-cluster APIBase when configured, and fall back
// to the issuer when it is not.
func TestOIDCBackchannelSplitsBrowserAndServerURLs(t *testing.T) {
	cfg := OIDCConfig{
		Issuer:  "https://auth.oci.local",
		APIBase: "http://zitadel-service.oci-core.svc.cluster.local:8080",
	}

	authorize := cfg.authorizeURL("https://customer.oci.local/oauth/v2/callback", "st", "ch")
	parsedAuthorize, err := url.Parse(authorize)
	require.NoError(t, err)
	assert.Equal(t, "https://auth.oci.local/oauth/v2/authorize", parsedAuthorize.Scheme+"://"+parsedAuthorize.Host+parsedAuthorize.Path)
	assert.Equal(t, "http://zitadel-service.oci-core.svc.cluster.local:8080/oauth/v2/token", cfg.tokenURL())
	assert.Equal(t, "http://zitadel-service.oci-core.svc.cluster.local:8080/oidc/v1/userinfo", cfg.userinfoURL())
	assert.Equal(t, "https://auth.oci.local/oidc/v1/end_session", cfg.endSessionURL("", ""))

	fallback := OIDCConfig{Issuer: "https://auth.oci.local/"}
	assert.Equal(t, "https://auth.oci.local/oauth/v2/token", fallback.tokenURL())
	assert.Equal(t, "https://auth.oci.local/oidc/v1/userinfo", fallback.userinfoURL())
}

func TestOIDCLoginNotConfiguredFailsClosed(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	bff := NewCustomerBFF(newMockCustomerBLLClient(), logger)
	bff.SetSessionStore(sessionvalkey.NewMemoryCustomerSessionStore())
	mux := http.NewServeMux()
	bff.RegisterRoutes(mux)

	req := httptest.NewRequest(http.MethodGet, oidcLoginPath, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
}

// runLoginHandshake performs the authorize step and returns the state plus
// the code challenge the fake IdP will later validate. It also verifies the
// login response binds the state to the short-lived browser cookie.
func runLoginHandshake(t *testing.T, mux *http.ServeMux) (state, codeChallenge, redirectURI string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, oidcLoginPath, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	require.Equal(t, http.StatusFound, rec.Code)
	parsed, err := url.Parse(rec.Header().Get("Location"))
	require.NoError(t, err)
	q := parsed.Query()
	state = q.Get("state")

	var binding *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == oidcStateCookieName {
			binding = c
		}
	}
	require.NotNil(t, binding, "login must bind the OIDC state to a browser cookie")
	assert.Equal(t, state, binding.Value)
	assert.True(t, binding.HttpOnly)
	assert.Equal(t, http.SameSiteLaxMode, binding.SameSite)
	assert.Greater(t, binding.MaxAge, 0, "binding cookie must be short-lived")

	return state, q.Get("code_challenge"), q.Get("redirect_uri")
}

// oidcBindingCookie builds the browser state-binding cookie for a state
// issued by runLoginHandshake (the cookie value equals the state).
func oidcBindingCookie(state string) *http.Cookie {
	return &http.Cookie{Name: oidcStateCookieName, Value: state}
}

func TestOIDCCallbackFullPKCEFlow(t *testing.T) {
	f := newFakeZitadel(t)
	_, mux, _, tokenStore := setupOIDCTestBFF(t, f.server.URL)

	state, challenge, _ := runLoginHandshake(t, mux)

	// Callback with the authorization code. The fake IdP records the token
	// request form so the test can verify the PKCE verifier the BFF sent
	// hashes (S256) to the challenge issued at the authorize endpoint.
	req := httptest.NewRequest(http.MethodGet, oidcCallbackPath+"?"+url.Values{
		"code":  {"fake-auth-code"},
		"state": {state},
	}.Encode(), nil)
	req.AddCookie(oidcBindingCookie(state))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	require.Equal(t, http.StatusFound, rec.Code, "body: %s", rec.Body.String())
	assert.True(t, f.tokenAuthOK, "token request must use confidential-client basic auth")
	assert.Equal(t, "fake-auth-code", f.tokenForm.Get("code"))
	assert.Equal(t, "https://customer.oci.local"+oidcCallbackPath, f.tokenForm.Get("redirect_uri"))
	require.NotEmpty(t, f.tokenForm.Get("code_verifier"))
	assert.Equal(t, challenge, pkceS256Challenge(f.tokenForm.Get("code_verifier")),
		"token endpoint code_verifier must satisfy the S256 challenge from the authorize request")
	assert.Equal(t, 1, f.userinfoCalls)

	// Redirect back to the portal with success.
	loc, err := url.Parse(rec.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "https://customer.oci.local/", loc.Scheme+"://"+loc.Host+loc.Path)
	assert.Equal(t, "success", loc.Query().Get("auth"))

	// Session cookie: opaque id only, Secure + HttpOnly + SameSite=Lax.
	var hostCookie *http.Cookie
	var legacyCookie *http.Cookie
	var csrfCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		switch c.Name {
		case "__Host-customer-session":
			hostCookie = c
		case "customer_session":
			legacyCookie = c
		case "csrf_token":
			csrfCookie = c
		}
	}
	require.NotNil(t, hostCookie, "__Host-customer-session cookie must be set")
	assert.True(t, hostCookie.Secure, "__Host-customer-session must be Secure (RFC 6265bis)")
	assert.True(t, hostCookie.HttpOnly)
	assert.Equal(t, http.SameSiteLaxMode, hostCookie.SameSite)
	require.NotNil(t, legacyCookie, "legacy customer_session cookie must be set")
	assert.True(t, legacyCookie.Secure, "legacy cookie carries the same bearer id and must be Secure")
	assert.True(t, legacyCookie.HttpOnly)
	assert.Equal(t, http.SameSiteLaxMode, legacyCookie.SameSite)
	assert.Equal(t, hostCookie.Value, legacyCookie.Value)
	assert.NotContains(t, hostCookie.Value, ".", "session cookie must be an opaque id, never a JWT")
	require.NotNil(t, csrfCookie)
	assert.True(t, csrfCookie.Secure, "CSRF cookie must be Secure")

	// Zero JWTs exposed to the browser: no cookie or header carries the
	// ZITADEL access/id tokens.
	for _, c := range rec.Result().Cookies() {
		assert.False(t, strings.HasPrefix(c.Value, "eyJ"), "cookie %s must never carry a JWT", c.Name)
	}
	assert.Empty(t, rec.Header().Get("X-ZITADEL-Access-Token"))

	// The one-shot state binding cookie is cleared by the callback.
	var bindingCleared bool
	for _, c := range rec.Result().Cookies() {
		if c.Name == oidcStateCookieName {
			assert.Equal(t, -1, c.MaxAge)
			bindingCleared = true
		}
	}
	assert.True(t, bindingCleared, "callback must clear the state binding cookie")

	// Tokens are stored exclusively server-side, keyed by the session id.
	bundle, ok := tokenStore.Tokens(context.Background(), hostCookie.Value)
	require.True(t, ok, "token bundle must be persisted server-side")
	assert.Equal(t, "fake-access-token", bundle.AccessToken)
	assert.Equal(t, "fake-refresh-token", bundle.RefreshToken)
	assert.Equal(t, f.expectedSub, bundle.Subject)

	// Session identity: seeded investors carry their canonical platform
	// customer id as the ZITADEL username (preferred_username claim).
	assert.Equal(t, f.expectedUN, bundle.Username)
}

func TestOIDCCallbackFallsBackToSubjectWithoutUsername(t *testing.T) {
	f := newFakeZitadel(t)
	f.expectedUN = ""
	f.expectedSub = "zitadel-sub-abc123"
	_, mux, _, tokenStore := setupOIDCTestBFF(t, f.server.URL)

	state, _, _ := runLoginHandshake(t, mux)
	req := httptest.NewRequest(http.MethodGet, oidcCallbackPath+"?code=fake-auth-code&state="+url.QueryEscape(state), nil)
	req.AddCookie(oidcBindingCookie(state))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	require.Equal(t, http.StatusFound, rec.Code, "body: %s", rec.Body.String())

	var hostCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "__Host-customer-session" {
			hostCookie = c
		}
	}
	require.NotNil(t, hostCookie)
	bundle, ok := tokenStore.Tokens(context.Background(), hostCookie.Value)
	require.True(t, ok)
	resolved := bundle.Subject
	if bundle.Username != "" {
		resolved = bundle.Username
	}
	assert.Equal(t, "zitadel-sub-abc123", resolved)
}

func TestOIDCCallbackRejectsUnknownState(t *testing.T) {
	f := newFakeZitadel(t)
	_, mux, _, _ := setupOIDCTestBFF(t, f.server.URL)

	req := httptest.NewRequest(http.MethodGet, oidcCallbackPath+"?code=fake-auth-code&state=forged-state", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	require.Equal(t, http.StatusFound, rec.Code)
	loc, err := url.Parse(rec.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "invalid_state", loc.Query().Get("auth_error"))
	for _, c := range rec.Result().Cookies() {
		assert.NotContains(t, []string{"customer_session", "__Host-customer-session", "csrf_token"}, c.Name,
			"no session may be created for an invalid state")
	}

	// The forged code was never exchanged.
	assert.Nil(t, f.tokenForm)
	assert.Equal(t, 0, f.userinfoCalls)
}

// TestOIDCCallbackRejectsCrossBrowserState covers the login CSRF attack: an
// attacker starts and authorizes their own OIDC flow, then plants the
// resulting callback URL in a victim's browser. The state is valid
// server-side, but without the browser-bound state cookie the callback must
// be rejected so the victim never lands in the attacker's session.
func TestOIDCCallbackRejectsCrossBrowserState(t *testing.T) {
	f := newFakeZitadel(t)
	_, mux, _, _ := setupOIDCTestBFF(t, f.server.URL)

	// The attacker's browser initiates the flow: the state goes live in the
	// server-side store, bound to the attacker's cookie only.
	state, _, _ := runLoginHandshake(t, mux)
	query := url.Values{"code": {"attacker-auth-code"}, "state": {state}}.Encode()

	// The victim's browser visits the planted callback URL carrying its own,
	// unrelated binding cookie: rejected before any code exchange.
	victimReq := httptest.NewRequest(http.MethodGet, oidcCallbackPath+"?"+query, nil)
	victimReq.AddCookie(&http.Cookie{Name: oidcStateCookieName, Value: "unrelated-victim-cookie"})
	victimRec := httptest.NewRecorder()
	mux.ServeHTTP(victimRec, victimReq)
	require.Equal(t, http.StatusFound, victimRec.Code)
	loc, err := url.Parse(victimRec.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "invalid_state", loc.Query().Get("auth_error"))
	for _, c := range victimRec.Result().Cookies() {
		assert.NotEqual(t, "__Host-customer-session", c.Name, "victim must not receive a session")
	}

	// The same callback URL with no binding cookie at all is rejected too.
	noCookieRec := httptest.NewRecorder()
	mux.ServeHTTP(noCookieRec, httptest.NewRequest(http.MethodGet, oidcCallbackPath+"?"+query, nil))
	require.Equal(t, http.StatusFound, noCookieRec.Code)
	loc2, err := url.Parse(noCookieRec.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "invalid_state", loc2.Query().Get("auth_error"))

	// The attacker's code was never exchanged and no userinfo was fetched.
	assert.Nil(t, f.tokenForm)
	assert.Equal(t, 0, f.userinfoCalls)
}

func TestOIDCCallbackStateIsSingleUse(t *testing.T) {
	f := newFakeZitadel(t)
	_, mux, _, _ := setupOIDCTestBFF(t, f.server.URL)

	state, _, _ := runLoginHandshake(t, mux)
	query := url.Values{"code": {"fake-auth-code"}, "state": {state}}.Encode()

	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodGet, oidcCallbackPath+"?"+query, nil)
	req1.AddCookie(oidcBindingCookie(state))
	mux.ServeHTTP(rec1, req1)
	require.Equal(t, http.StatusFound, rec1.Code)

	// Replay with the same state (and the cookie the server already cleared
	// server-side) must be rejected.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, oidcCallbackPath+"?"+query, nil)
	req2.AddCookie(oidcBindingCookie(state))
	mux.ServeHTTP(rec2, req2)
	require.Equal(t, http.StatusFound, rec2.Code)
	loc, err := url.Parse(rec2.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "invalid_state", loc.Query().Get("auth_error"))
}

func TestOIDCCallbackProviderErrorRedirectsSafely(t *testing.T) {
	f := newFakeZitadel(t)
	_, mux, _, _ := setupOIDCTestBFF(t, f.server.URL)

	req := httptest.NewRequest(http.MethodGet, oidcCallbackPath+"?error=access_denied&state=anything", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	require.Equal(t, http.StatusFound, rec.Code)
	loc, err := url.Parse(rec.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "provider_error", loc.Query().Get("auth_error"))
}

func TestSelfAssertedLoginRejectedInProduction(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	bff := NewCustomerBFF(newMockCustomerBLLClient(), logger)
	bff.SetSessionStore(sessionvalkey.NewMemoryCustomerSessionStore())
	bff.SetIsProd(true)
	mux := http.NewServeMux()
	bff.RegisterRoutes(mux)

	body := strings.NewReader(`{"customer_id":"018e0000-0000-7000-8000-000000000099","name":"Arthur Pendelton","email":"arthur@oci.local"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/customer/auth/login", body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Contains(t, rec.Body.String(), "self-asserted login is disabled in production")
	// No session cookie may be issued by the rejected request.
	for _, c := range rec.Result().Cookies() {
		assert.NotEqual(t, "__Host-customer-session", c.Name)
	}
}

func TestSelfAssertedLoginAllowedOutsideProduction(t *testing.T) {
	_, mux := setupTestBFF()

	body := strings.NewReader(`{"customer_id":"018e0000-0000-7000-8000-000000000099","name":"Arthur Pendelton","email":"arthur@oci.local"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/customer/auth/login", body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var hostCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "__Host-customer-session" {
			hostCookie = c
		}
	}
	require.NotNil(t, hostCookie)
	assert.True(t, hostCookie.Secure, "__Host-customer-session must be Secure")
	assert.True(t, hostCookie.HttpOnly)
	assert.Equal(t, http.SameSiteLaxMode, hostCookie.SameSite)
}

func TestRegisterSetsSecureHostCookie(t *testing.T) {
	_, mux := setupTestBFF()

	body := strings.NewReader(`{"full_name":"New Investor","email":"new@investor.com","password":"Str0ng!Passw0rd","bank_public_token":"tok-123","target_fund":"OCI Alpha Growth Fund"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/customer/auth/register", body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	require.Equal(t, http.StatusCreated, rec.Code, "body: %s", rec.Body.String())
	var hostCookie, csrfCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		switch c.Name {
		case "__Host-customer-session":
			hostCookie = c
		case "csrf_token":
			csrfCookie = c
		}
	}
	require.NotNil(t, hostCookie)
	assert.True(t, hostCookie.Secure)
	assert.True(t, hostCookie.HttpOnly)
	assert.Equal(t, http.SameSiteLaxMode, hostCookie.SameSite)
	require.NotNil(t, csrfCookie)
	assert.True(t, csrfCookie.Secure)
}

func TestOIDCLogoutRequiresCSRFAndClearsTokens(t *testing.T) {
	f := newFakeZitadel(t)
	bff, mux, _, tokenStore := setupOIDCTestBFF(t, f.server.URL)

	// Establish a full session via the callback flow.
	state, _, _ := runLoginHandshake(t, mux)
	cbReq := httptest.NewRequest(http.MethodGet, oidcCallbackPath+"?code=fake-auth-code&state="+url.QueryEscape(state), nil)
	cbReq.AddCookie(oidcBindingCookie(state))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, cbReq)
	require.Equal(t, http.StatusFound, rec.Code)
	var sessionCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "__Host-customer-session" {
			sessionCookie = c
		}
	}
	require.NotNil(t, sessionCookie)

	_, ok := tokenStore.Tokens(context.Background(), sessionCookie.Value)
	require.True(t, ok)

	// The old state-changing GET logout route must be gone and must not
	// touch the session when navigated to.
	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/customer/auth/oidc/logout", nil)
	getReq.AddCookie(sessionCookie)
	getRec := httptest.NewRecorder()
	mux.ServeHTTP(getRec, getReq)
	assert.Equal(t, http.StatusNotFound, getRec.Code)
	_, sessOK := bff.sessions.Get(sessionCookie.Value)
	assert.True(t, sessOK, "GET logout navigation must not delete the session")

	// Logout without the double-submit CSRF token is rejected; the session
	// survives so a cross-site request cannot force a logout.
	noCSRFReq := httptest.NewRequest(http.MethodPost, "/api/v1/customer/auth/logout", nil)
	noCSRFReq.AddCookie(sessionCookie)
	noCSRFRec := httptest.NewRecorder()
	mux.ServeHTTP(noCSRFRec, noCSRFReq)
	require.Equal(t, http.StatusForbidden, noCSRFRec.Code)
	_, sessOK = bff.sessions.Get(sessionCookie.Value)
	assert.True(t, sessOK, "CSRF-less logout must not delete the session")

	// The CSRF-protected POST performs the RP-initiated logout.
	logoutReq := httptest.NewRequest(http.MethodPost, "/api/v1/customer/auth/logout", nil)
	logoutReq.AddCookie(sessionCookie)
	logoutReq.AddCookie(&http.Cookie{Name: "csrf_token", Value: "test-csrf-token"})
	logoutReq.Header.Set("X-CSRF-Token", "test-csrf-token")
	logoutRec := httptest.NewRecorder()
	mux.ServeHTTP(logoutRec, logoutReq)
	require.Equal(t, http.StatusOK, logoutRec.Code)

	var payload map[string]string
	require.NoError(t, json.Unmarshal(logoutRec.Body.Bytes(), &payload))
	assert.Equal(t, "logged_out", payload["status"])
	loc, err := url.Parse(payload["logout_url"])
	require.NoError(t, err)
	assert.Equal(t, f.server.URL+"/oidc/v1/end_session", loc.Scheme+"://"+loc.Host+loc.Path)
	assert.Equal(t, "https://customer.oci.local/", loc.Query().Get("post_logout_redirect_uri"))
	assert.NotEmpty(t, loc.Query().Get("id_token_hint"), "RP-initiated logout must present the id_token_hint")

	// Local session and stored tokens are gone.
	_, ok = tokenStore.Tokens(context.Background(), sessionCookie.Value)
	assert.False(t, ok)
	_, sessOK = bff.sessions.Get(sessionCookie.Value)
	assert.False(t, sessOK)

	// Expired cookies are emitted.
	var cleared bool
	for _, c := range logoutRec.Result().Cookies() {
		if c.Name == "__Host-customer-session" {
			assert.Equal(t, -1, c.MaxAge)
			cleared = true
		}
	}
	assert.True(t, cleared)
}

func TestLogoutResponseIncludesRPInitiatedLogoutURL(t *testing.T) {
	f := newFakeZitadel(t)
	_, mux, _, _ := setupOIDCTestBFF(t, f.server.URL)

	state, _, _ := runLoginHandshake(t, mux)
	cbReq := httptest.NewRequest(http.MethodGet, oidcCallbackPath+"?code=fake-auth-code&state="+url.QueryEscape(state), nil)
	cbReq.AddCookie(oidcBindingCookie(state))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, cbReq)
	require.Equal(t, http.StatusFound, rec.Code)

	var sessionCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "__Host-customer-session" {
			sessionCookie = c
		}
	}
	require.NotNil(t, sessionCookie)

	logoutReq := httptest.NewRequest(http.MethodPost, "/api/v1/customer/auth/logout", nil)
	logoutReq.AddCookie(sessionCookie)
	logoutReq.AddCookie(&http.Cookie{Name: "csrf_token", Value: "test-csrf-token"})
	logoutReq.Header.Set("X-CSRF-Token", "test-csrf-token")
	logoutRec := httptest.NewRecorder()
	mux.ServeHTTP(logoutRec, logoutReq)
	require.Equal(t, http.StatusOK, logoutRec.Code)

	var payload map[string]string
	require.NoError(t, json.Unmarshal(logoutRec.Body.Bytes(), &payload))
	assert.Equal(t, "logged_out", payload["status"])
	assert.Contains(t, payload["logout_url"], "/oidc/v1/end_session")
}

func TestPKCEVerifierAndChallenge(t *testing.T) {
	verifier, err := generatePKCEVerifier()
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(verifier), 43)
	assert.LessOrEqual(t, len(verifier), 128)
	assert.NotContains(t, verifier, "=")

	// Known-answer S256 check: challenge = base64url(sha256(verifier)).
	sum := sha256.Sum256([]byte(verifier))
	expected := base64.RawURLEncoding.EncodeToString(sum[:])
	assert.Equal(t, expected, pkceS256Challenge(verifier))

	state, err := generateOIDCState()
	require.NoError(t, err)
	assert.Len(t, state, 64)
}

func TestResolveOIDCCustomerIDPrefersUsername(t *testing.T) {
	assert.Equal(t, "platform-cust-id", resolveOIDCCustomerID(&oidcUserInfo{
		Subject:           "zitadel-sub",
		PreferredUsername: "platform-cust-id",
	}, ""))
	assert.Equal(t, "zitadel-sub", resolveOIDCCustomerID(&oidcUserInfo{
		Subject:           "zitadel-sub",
		PreferredUsername: "  ",
	}, ""))
}

func TestResolveOIDCCustomerIDDomainSuffixAndUUIDSubject(t *testing.T) {
	const custUUID = "11111111-1111-7111-8111-111111111111"
	const subUUID = "22222222-2222-7222-8222-222222222222"

	cases := []struct {
		name      string
		claims    oidcUserInfo
		orgDomain string
		want      string
	}{
		{
			name:      "bare UUID preferred_username with configured org domain",
			claims:    oidcUserInfo{Subject: subUUID, PreferredUsername: custUUID},
			orgDomain: "oci.dev.auth.oci.local",
			want:      custUUID,
		},
		{
			name:   "bare UUID preferred_username with unconfigured org domain falls back to subject",
			claims: oidcUserInfo{Subject: subUUID, PreferredUsername: custUUID},
			want:   subUUID,
		},
		{
			name:      "UUID preferred_username with configured org domain suffix",
			claims:    oidcUserInfo{Subject: subUUID, PreferredUsername: custUUID + "@oci.dev.auth.oci.local"},
			orgDomain: "oci.dev.auth.oci.local",
			want:      custUUID,
		},
		{
			name:   "UUID preferred_username with foreign domain falls back to subject",
			claims: oidcUserInfo{Subject: subUUID, PreferredUsername: custUUID + "@other.example"},
			want:   subUUID,
		},
		{
			name:      "UUID preferred_username with unconfigured domain falls back to subject",
			claims:    oidcUserInfo{Subject: subUUID, PreferredUsername: custUUID + "@oci.dev.auth.oci.local"},
			orgDomain: "",
			want:      subUUID,
		},
		{
			name:   "email preferred_username falls back to UUID subject",
			claims: oidcUserInfo{Subject: subUUID, PreferredUsername: "investor@example.test"},
			want:   subUUID,
		},
		{
			name:   "non-UUID preferred_username with non-UUID subject keeps preferred_username",
			claims: oidcUserInfo{Subject: "non-uuid-sub", PreferredUsername: "investor@example.test"},
			want:   "investor@example.test",
		},
		{
			name:   "empty preferred_username falls back to subject",
			claims: oidcUserInfo{Subject: " " + subUUID + " ", PreferredUsername: ""},
			want:   subUUID,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, resolveOIDCCustomerID(&tc.claims, tc.orgDomain))
		})
	}
}

func TestOIDCBackchannelAppliesIssuerHost(t *testing.T) {
	var seenTokenHost, seenUserinfoHost, seenTokenProto, seenUserinfoProto string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/v2/token":
			seenTokenHost = r.Host
			seenTokenProto = r.Header.Get("X-Forwarded-Proto")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"tok-1","id_token":"id-1","token_type":"Bearer","expires_in":300}`))
		case "/oidc/v1/userinfo":
			seenUserinfoHost = r.Host
			seenUserinfoProto = r.Header.Get("X-Forwarded-Proto")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sub":"11111111-1111-7111-8111-111111111111","email":"arthur@oci.local","name":"Arthur"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := OIDCConfig{
		Issuer:       "https://dev.auth.oci.local",
		APIBase:      srv.URL,
		ClientID:     "cid",
		ClientSecret: "csecret",
		PublicURL:    "https://dev.customer.oci.local",
	}
	b := &CustomerBFF{oidcHTTPClient: srv.Client()}

	tokens, err := b.exchangeOIDCCode(context.Background(), cfg, "code-1", "verifier-1", "https://dev.customer.oci.local/api/v1/customer/auth/oidc/callback")
	require.NoError(t, err)
	assert.Equal(t, "tok-1", tokens.AccessToken)
	assert.Equal(t, "dev.auth.oci.local", seenTokenHost)
	assert.Equal(t, "https", seenTokenProto)

	claims, err := b.fetchOIDCUserInfo(context.Background(), cfg, tokens.AccessToken)
	require.NoError(t, err)
	assert.Equal(t, "arthur@oci.local", claims.Email)
	assert.Equal(t, "dev.auth.oci.local", seenUserinfoHost)
	assert.Equal(t, "https", seenUserinfoProto)
}
