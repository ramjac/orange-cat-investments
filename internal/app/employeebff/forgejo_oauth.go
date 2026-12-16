package employeebff

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	cachevalkey "github.com/orange-cat-investments/oci/pkg/cache/valkey"
)

// ForgejoOAuthConfig holds the Forgejo OAuth2 Authorization Code relying-party
// configuration for the Employee BFF. When ClientID/ClientSecret are empty the
// OAuth2 flow is disabled and the login endpoints fail closed with 503.
type ForgejoOAuthConfig struct {
	// ClientID and ClientSecret identify the confidential Forgejo OAuth2
	// application registered for the Employee Portal.
	ClientID     string
	ClientSecret string
	// PublicURL is the Employee Portal origin used to derive the OAuth2
	// callback URI and the post-login redirect, e.g. https://employee.oci.local.
	PublicURL string
	// BrowserBaseURL is the Forgejo origin the employee's browser can reach
	// (e.g. https://forgejo.oci.local), used exclusively for the authorize
	// redirect. Server-side token exchange and user API calls keep using the
	// internal forgejoURL. When empty the internal forgejoURL is used, which
	// only works when the browser can resolve it (local development).
	BrowserBaseURL string
	// Scopes requested at the Forgejo authorize endpoint (default "read:user").
	Scopes string

	// Endpoint path overrides (Forgejo is Gitea-compatible; defaults target
	// /login/oauth/authorize, /login/oauth/access_token and /api/v1/user).
	AuthorizePath string
	TokenPath     string
	UserAPIPath   string
}

// Enabled reports whether a full OAuth2 configuration is present.
func (c ForgejoOAuthConfig) Enabled() bool {
	return strings.TrimSpace(c.ClientID) != "" &&
		strings.TrimSpace(c.ClientSecret) != ""
}

func (c ForgejoOAuthConfig) authorizePath() string {
	if c.AuthorizePath != "" {
		return c.AuthorizePath
	}
	return "/login/oauth/authorize"
}

func (c ForgejoOAuthConfig) tokenPath() string {
	if c.TokenPath != "" {
		return c.TokenPath
	}
	return "/login/oauth/access_token"
}

func (c ForgejoOAuthConfig) userAPIPath() string {
	if c.UserAPIPath != "" {
		return c.UserAPIPath
	}
	return "/api/v1/user"
}

func (c ForgejoOAuthConfig) scopes() string {
	if strings.TrimSpace(c.Scopes) != "" {
		return strings.TrimSpace(c.Scopes)
	}
	return "read:user"
}

func (c ForgejoOAuthConfig) forgejoBase(forgejoURL string) string {
	return strings.TrimRight(strings.TrimSpace(forgejoURL), "/")
}

// authorizeURL builds the Forgejo authorization endpoint URL for the
// Authorization Code flow. The browser-facing BrowserBaseURL wins over the
// server-side forgejoURL because the redirect is followed by the employee's
// browser, which cannot resolve cluster-internal service addresses.
func (c ForgejoOAuthConfig) authorizeURL(forgejoURL, redirectURI, state string) string {
	base := c.forgejoBase(forgejoURL)
	if pub := strings.TrimSpace(c.BrowserBaseURL); pub != "" {
		base = strings.TrimRight(pub, "/")
	}
	q := url.Values{}
	q.Set("client_id", strings.TrimSpace(c.ClientID))
	q.Set("redirect_uri", redirectURI)
	q.Set("response_type", "code")
	q.Set("scope", c.scopes())
	q.Set("state", state)
	return base + c.authorizePath() + "?" + q.Encode()
}

// tokenEndpoint returns the Forgejo OAuth2 token endpoint URL.
func (c ForgejoOAuthConfig) tokenEndpoint(forgejoURL string) string {
	return c.forgejoBase(forgejoURL) + c.tokenPath()
}

// userEndpoint returns the Forgejo user API endpoint URL.
func (c ForgejoOAuthConfig) userEndpoint(forgejoURL string) string {
	return c.forgejoBase(forgejoURL) + c.userAPIPath()
}

// redirectURIFor resolves the absolute OAuth2 callback URI. PublicURL wins when
// configured; otherwise the URI is derived from the inbound request so local
// development proxies keep working.
func (c ForgejoOAuthConfig) redirectURIFor(r *http.Request) string {
	if pub := strings.TrimSpace(c.PublicURL); pub != "" {
		return strings.TrimRight(pub, "/") + forgejoOAuthCallbackPath
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	} else if fwd := r.Header.Get("X-Forwarded-Proto"); fwd != "" {
		parts := strings.Split(fwd, ",")
		scheme = strings.TrimSpace(parts[0])
	}
	host := r.Host
	if xfh := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); xfh != "" {
		host = strings.TrimSpace(strings.Split(xfh, ",")[0])
	}
	return scheme + "://" + host + forgejoOAuthCallbackPath
}

const (
	forgejoOAuthLoginPath       = "/api/v1/employee/auth/forgejo/oidc/login"
	forgejoOAuthCallbackPath    = "/api/v1/employee/auth/forgejo/oidc/callback"
	forgejoOAuthStateTTL        = 5 * time.Minute
	forgejoOAuthStateBytes      = 24
	forgejoMaxResponseBytes     = 1 << 20
	forgejoOAuthStateCookieName = "forgejo_login_state"
)

// forgejoOAuthStateBinding is the server-side record bound to a one-time flow
// state: the exact redirect URI used at the authorize endpoint (the token
// endpoint requires a byte-identical value).
type forgejoOAuthStateBinding struct {
	RedirectURI string `json:"redirect_uri"`
}

// forgejoStateStore persists one-time OAuth2 flow states.
type forgejoStateStore interface {
	SaveState(ctx context.Context, state string, binding *forgejoOAuthStateBinding, ttl time.Duration) error
	ConsumeState(ctx context.Context, state string) (*forgejoOAuthStateBinding, bool)
}

// forgejoUserProfile is the decoded Forgejo /api/v1/user identity payload.
// The Forgejo/Gitea API marshals the account name canonically as `login`;
// older clients may also see the backward-compat `username` mirror field,
// so both are accepted (login wins).
type forgejoUserProfile struct {
	ID       int64  `json:"id"`
	Login    string `json:"login"`
	UserName string `json:"username"`
	Email    string `json:"email"`
	FullName string `json:"full_name"`
	IsAdmin  bool   `json:"is_admin"`
}

// cacheOAuthStateStore persists OAuth2 flow states in the shared Valkey-backed
// cache (in-memory fallback when Valkey is unavailable), so one-time state
// validation survives multi-replica deployments.
type cacheOAuthStateStore struct {
	cache cachevalkey.Cache
}

const forgejoOAuthStateKeyPrefix = "employeebff:forgejo_oauth_state:"

// NewForgejoStateStore wraps a shared cachevalkey.Cache; when the cache is
// nil it falls back to a standalone in-memory cache so local development and
// unit tests keep working.
func NewForgejoStateStore(c cachevalkey.Cache) forgejoStateStore {
	if c == nil {
		c = cachevalkey.NewMemoryCache()
	}
	return &cacheOAuthStateStore{cache: c}
}

func (s *cacheOAuthStateStore) SaveState(ctx context.Context, state string, binding *forgejoOAuthStateBinding, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = forgejoOAuthStateTTL
	}
	data, err := json.Marshal(binding)
	if err != nil {
		return err
	}
	return s.cache.SetRaw(ctx, forgejoOAuthStateKeyPrefix+state, data, ttl)
}

func (s *cacheOAuthStateStore) ConsumeState(ctx context.Context, state string) (*forgejoOAuthStateBinding, bool) {
	key := forgejoOAuthStateKeyPrefix + state
	// ConsumeRaw is an atomic get-and-delete: one-time use is enforced even
	// when replicas receive concurrent callbacks for the same state, and the
	// deletion can never be lost between a separate read and delete.
	data, found, err := s.cache.ConsumeRaw(ctx, key)
	if err != nil || !found {
		return nil, false
	}
	var binding forgejoOAuthStateBinding
	if err := json.Unmarshal(data, &binding); err != nil {
		return nil, false
	}
	return &binding, true
}

// setForgejoStateBindingCookie binds the one-time OAuth2 flow state to the
// initiating browser via short-lived HttpOnly cookies (mirrors the customer
// BFF OIDC binding). SameSite=Lax rides the top-level callback navigation
// coming back from Forgejo. The __Host-prefixed variant is always Secure
// (RFC 6265bis); the non-prefixed mirror keeps local HTTP development
// working, matching the employee session cookie convention.
func setForgejoStateBindingCookie(w http.ResponseWriter, state string) {
	maxAge := int(forgejoOAuthStateTTL.Seconds())
	http.SetCookie(w, &http.Cookie{
		Name:     forgejoOAuthStateCookieName,
		Value:    state,
		Path:     "/",
		HttpOnly: true,
		Secure:   false,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     "__Host-" + forgejoOAuthStateCookieName,
		Value:    state,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
}

// clearForgejoStateBindingCookies expires the state binding cookies; the
// binding is single-use, so the callback consumes it regardless of whether
// the state itself validates.
func clearForgejoStateBindingCookies(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     forgejoOAuthStateCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     "__Host-" + forgejoOAuthStateCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		MaxAge:   -1,
	})
}

// forgejoStateBindingFromRequest returns the browser-bound state value, if
// any (preferring the Secure __Host- variant).
func forgejoStateBindingFromRequest(r *http.Request) string {
	if c, err := r.Cookie("__Host-" + forgejoOAuthStateCookieName); err == nil && c.Value != "" {
		return c.Value
	}
	if c, err := r.Cookie(forgejoOAuthStateCookieName); err == nil && c.Value != "" {
		return c.Value
	}
	return ""
}

// exchangeForgejoCode swaps an authorization code for an access token at the
// Forgejo token endpoint using confidential-client Basic authentication.
func (h *AuthHandler) exchangeForgejoCode(r *http.Request, code, redirectURI string) (string, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)

	reqURL := h.oauthCfg.tokenEndpoint(h.forgejoURL)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, reqURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("failed to build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(strings.TrimSpace(h.oauthCfg.ClientID), strings.TrimSpace(h.oauthCfg.ClientSecret))

	resp, err := h.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("token endpoint unreachable: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, forgejoMaxResponseBytes))
	if err != nil {
		return "", fmt.Errorf("failed to read token response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token endpoint returned status %d", resp.StatusCode)
	}

	var jsonToken struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &jsonToken); err == nil && jsonToken.AccessToken != "" {
		return jsonToken.AccessToken, nil
	}

	values, err := url.ParseQuery(string(body))
	if err != nil {
		return "", fmt.Errorf("unparseable token response")
	}
	if accessToken := values.Get("access_token"); accessToken != "" {
		return accessToken, nil
	}
	return "", fmt.Errorf("token response missing access_token")
}

// fetchForgejoUser resolves the authenticated Forgejo identity for an access
// token via the Forgejo user API.
func (h *AuthHandler) fetchForgejoUser(r *http.Request, accessToken string) (*forgejoUserProfile, error) {
	reqURL := h.oauthCfg.userEndpoint(h.forgejoURL)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to build user request: %w", err)
	}
	req.Header.Set("Authorization", "token "+accessToken)

	resp, err := h.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("user endpoint unreachable: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("user endpoint returned status %d", resp.StatusCode)
	}

	var profile forgejoUserProfile
	if err := json.NewDecoder(io.LimitReader(resp.Body, forgejoMaxResponseBytes)).Decode(&profile); err != nil {
		return nil, fmt.Errorf("failed to parse Forgejo identity response: %w", err)
	}
	if profile.UserName == "" {
		// The canonical API field is `login`; `username` is only a backward-
		// compat mirror, so prefer whatever the provider actually returned.
		profile.UserName = profile.Login
	}
	if profile.UserName == "" {
		return nil, fmt.Errorf("Forgejo identity response missing username")
	}
	return &profile, nil
}

// portalRedirectBase resolves the portal origin that the OAuth2 callback
// redirects back to after establishing the session.
func (h *AuthHandler) portalRedirectBase() string {
	if pub := strings.TrimSpace(h.oauthCfg.PublicURL); pub != "" {
		return strings.TrimRight(pub, "/")
	}
	return "/"
}
