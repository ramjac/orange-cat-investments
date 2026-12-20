package customerbff

import (
	"context"
	crand "crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// OIDCConfig holds the ZITADEL OIDC Relying-Party configuration for the
// Customer BFF. When Issuer is empty the OIDC flow is disabled and the BFF
// fails closed on authenticated routes (self-asserted login remains only for
// non-production development mode).
type OIDCConfig struct {
	// Issuer is the public ZITADEL issuer URL, e.g. https://auth.oci.local.
	Issuer string
	// APIBase is the in-cluster backchannel base URL used for the
	// server-side token and userinfo calls, e.g.
	// http://zitadel-service.oci-core.svc.cluster.local:8080. The browser
	// always faces the public Issuer (authorize and end_session redirects),
	// while the BFF's NetworkPolicy only permits egress to the ZITADEL pod
	// on port 8080, not to the edge gateway on 443. When empty, server-side
	// calls fall back to the public Issuer.
	APIBase string
	// ClientID and ClientSecret identify the confidential ZITADEL web app.
	ClientID     string
	ClientSecret string
	// PublicURL is the customer portal origin used to derive the OIDC
	// redirect URI and post-logout redirect, e.g. https://customer.oci.local.
	PublicURL string
	// Scopes requested at the authorize endpoint (default "openid profile email").
	Scopes string
	// OrgDomain is the ZITADEL organization domain (e.g. the org primary
	// domain). A UUID preferred_username is only unwrapped from a
	// <uuid>@<domain> form when the domain matches this value exactly;
	// when empty, no suffix is ever stripped. This prevents an identity
	// at a foreign domain from claiming another customer's UUID.
	OrgDomain string

	// Endpoint path overrides (rarely needed; defaults target ZITADEL v2's
	// OIDC surface: /oauth/v2/authorize, /oauth/v2/token, /oidc/v1/userinfo,
	// and the /oidc/v1/end_session RP-initiated logout endpoint, matching
	// zitadel/internal/api/oidc/server.go endpoint registration).
	AuthPath       string
	TokenPath      string
	UserinfoPath   string
	EndSessionPath string
}

// Enabled reports whether a full OIDC configuration is present.
func (c OIDCConfig) Enabled() bool {
	return strings.TrimSpace(c.Issuer) != "" &&
		strings.TrimSpace(c.ClientID) != "" &&
		strings.TrimSpace(c.ClientSecret) != ""
}

func (c OIDCConfig) authPath() string {
	if c.AuthPath != "" {
		return c.AuthPath
	}
	return "/oauth/v2/authorize"
}

func (c OIDCConfig) tokenPath() string {
	if c.TokenPath != "" {
		return c.TokenPath
	}
	return "/oauth/v2/token"
}

func (c OIDCConfig) userinfoPath() string {
	if c.UserinfoPath != "" {
		return c.UserinfoPath
	}
	return "/oidc/v1/userinfo"
}

func (c OIDCConfig) endSessionPath() string {
	if c.EndSessionPath != "" {
		return c.EndSessionPath
	}
	return "/oidc/v1/end_session"
}

func (c OIDCConfig) issuerBase() string {
	return strings.TrimRight(strings.TrimSpace(c.Issuer), "/")
}

// apiBase returns the base URL for server-side OIDC backchannel calls
// (token, userinfo). It prefers the in-cluster APIBase when configured and
// falls back to the public issuer otherwise.
func (c OIDCConfig) apiBase() string {
	if base := strings.TrimRight(strings.TrimSpace(c.APIBase), "/"); base != "" {
		return base
	}
	return c.issuerBase()
}

// authorizeURL builds the ZITADEL authorization endpoint URL for the
// Authorization Code + PKCE flow.
func (c OIDCConfig) authorizeURL(redirectURI, state, codeChallenge string) string {
	q := url.Values{}
	q.Set("client_id", c.ClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("response_type", "code")
	q.Set("scope", c.scopes())
	q.Set("state", state)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	q.Set("response_mode", "query")
	return c.issuerBase() + c.authPath() + "?" + q.Encode()
}

// tokenURL returns the ZITADEL token endpoint URL for the server-side
// backchannel (in-cluster APIBase when configured, else the public issuer).
func (c OIDCConfig) tokenURL() string {
	return c.apiBase() + c.tokenPath()
}

// userinfoURL returns the ZITADEL userinfo endpoint URL for the server-side
// backchannel (in-cluster APIBase when configured, else the public issuer).
func (c OIDCConfig) userinfoURL() string {
	return c.apiBase() + c.userinfoPath()
}

// applyIssuerHost sets the HTTP Host (and X-Forwarded-Proto) header to the
// configured public Issuer host when backchannel calls traverse the internal
// APIBase service URL, so ZITADEL routes virtual-host OIDC requests properly.
func (c OIDCConfig) applyIssuerHost(req *http.Request) {
	if strings.TrimSpace(c.APIBase) == "" || strings.TrimSpace(c.Issuer) == "" {
		return
	}
	u, err := url.Parse(c.issuerBase())
	if err != nil || u.Host == "" {
		return
	}
	req.Host = u.Host
	if u.Scheme != "" {
		req.Header.Set("X-Forwarded-Proto", u.Scheme)
	}
}

// endSessionURL builds the RP-initiated logout URL. ZITADEL requires the
// post_logout_redirect_uri to be registered on the OIDC application.
func (c OIDCConfig) endSessionURL(idTokenHint, postLogoutRedirect string) string {
	q := url.Values{}
	if idTokenHint != "" {
		q.Set("id_token_hint", idTokenHint)
		q.Set("client_id", c.ClientID)
	}
	if postLogoutRedirect != "" {
		q.Set("post_logout_redirect_uri", postLogoutRedirect)
	}
	endpoint := c.issuerBase() + c.endSessionPath()
	if encoded := q.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}
	return endpoint
}

func (c OIDCConfig) scopes() string {
	if strings.TrimSpace(c.Scopes) != "" {
		return strings.TrimSpace(c.Scopes)
	}
	return "openid profile email"
}

// redirectURIFor resolves the absolute OIDC callback URI. PublicURL wins when
// configured; otherwise the URI is derived from the inbound request so local
// development proxies keep working.
func (c OIDCConfig) redirectURIFor(r *http.Request) string {
	if pub := strings.TrimSpace(c.PublicURL); pub != "" {
		return strings.TrimRight(pub, "/") + oidcCallbackPath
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
	return scheme + "://" + host + oidcCallbackPath
}

const (
	oidcLoginPath       = "/api/v1/customer/auth/oidc/login"
	oidcCallbackPath    = "/api/v1/customer/auth/oidc/callback"
	oidcStateTTL        = 5 * time.Minute
	oidcTokenTTL        = 24 * time.Hour
	oidcVerifierBytes   = 32
	oidcStateCookieName = "oidc_login_state"
)

// oidcTokenBundle stores the ZITADEL-issued tokens for an authenticated
// customer session. Tokens live exclusively server-side (Valkey in
// production, in-memory for local development/tests) and are never exposed
// to the browser: the browser only receives the opaque session cookie.
type oidcTokenBundle struct {
	Subject      string    `json:"sub"`
	Email        string    `json:"email,omitempty"`
	Name         string    `json:"name,omitempty"`
	Username     string    `json:"username,omitempty"`
	AccessToken  string    `json:"access_token"`
	IDToken      string    `json:"id_token,omitempty"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	TokenType    string    `json:"token_type,omitempty"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// oidcStateBinding is the server-side record bound to a one-time flow state:
// the PKCE code verifier and the exact redirect URI used at the authorize
// endpoint (the token endpoint requires a byte-identical value).
type oidcStateBinding struct {
	CodeVerifier string `json:"code_verifier"`
	RedirectURI  string `json:"redirect_uri"`
}

// oidcStore persists OIDC authorization state (one-time, short TTL) and the
// exchanged token bundles keyed by session ID.
type oidcStore interface {
	SaveState(ctx context.Context, state string, binding *oidcStateBinding, ttl time.Duration) error
	ConsumeState(ctx context.Context, state string) (*oidcStateBinding, bool)
	SaveTokens(ctx context.Context, sessionID string, bundle *oidcTokenBundle, ttl time.Duration) error
	Tokens(ctx context.Context, sessionID string) (*oidcTokenBundle, bool)
	DeleteTokens(ctx context.Context, sessionID string)
}

// --- In-memory implementation (local development & unit tests) ---

type memoryOIDCEntry struct {
	value     string
	expiresAt time.Time
}

type memoryOIDCStore struct {
	mu     sync.RWMutex
	states map[string]memoryOIDCEntry
	tokens map[string]memoryOIDCEntry
}

func NewMemoryOIDCStore() oidcStore {
	return &memoryOIDCStore{
		states: make(map[string]memoryOIDCEntry),
		tokens: make(map[string]memoryOIDCEntry),
	}
}

func (s *memoryOIDCStore) SaveState(_ context.Context, state string, binding *oidcStateBinding, ttl time.Duration) error {
	data, err := json.Marshal(binding)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked()
	s.states[state] = memoryOIDCEntry{value: string(data), expiresAt: time.Now().Add(ttl)}
	return nil
}

func (s *memoryOIDCStore) ConsumeState(_ context.Context, state string) (*oidcStateBinding, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.states[state]
	delete(s.states, state)
	if !ok || time.Now().After(entry.expiresAt) {
		return nil, false
	}
	var binding oidcStateBinding
	if err := json.Unmarshal([]byte(entry.value), &binding); err != nil {
		return nil, false
	}
	return &binding, true
}

func (s *memoryOIDCStore) SaveTokens(_ context.Context, sessionID string, bundle *oidcTokenBundle, ttl time.Duration) error {
	data, err := json.Marshal(bundle)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked()
	s.tokens[sessionID] = memoryOIDCEntry{value: string(data), expiresAt: time.Now().Add(ttl)}
	return nil
}

func (s *memoryOIDCStore) Tokens(_ context.Context, sessionID string) (*oidcTokenBundle, bool) {
	s.mu.RLock()
	entry, ok := s.tokens[sessionID]
	s.mu.RUnlock()
	if !ok || time.Now().After(entry.expiresAt) {
		return nil, false
	}
	var bundle oidcTokenBundle
	if err := json.Unmarshal([]byte(entry.value), &bundle); err != nil {
		return nil, false
	}
	return &bundle, true
}

func (s *memoryOIDCStore) DeleteTokens(_ context.Context, sessionID string) {
	s.mu.Lock()
	delete(s.tokens, sessionID)
	s.mu.Unlock()
}

func (s *memoryOIDCStore) pruneLocked() {
	now := time.Now()
	for k, v := range s.states {
		if now.After(v.expiresAt) {
			delete(s.states, k)
		}
	}
	for k, v := range s.tokens {
		if now.After(v.expiresAt) {
			delete(s.tokens, k)
		}
	}
}

// --- Valkey implementation (production) ---

type valkeyOIDCStore struct {
	client *redis.Client
	logger *slog.Logger
}

// NewValkeyOIDCStore creates a Valkey-backed OIDC state/token store, falling
// back to the in-memory store when Valkey is unavailable (mirrors the
// customer session store behavior so local development keeps working).
func NewValkeyOIDCStore(addr, password string, db int, logger *slog.Logger) oidcStore {
	if logger == nil {
		logger = slog.Default()
	}
	if strings.TrimSpace(addr) == "" {
		logger.Info("VALKEY_ADDR not specified, using in-memory OIDC state/token store")
		return NewMemoryOIDCStore()
	}

	client := redis.NewClient(&redis.Options{
		Addr:     addr,
		Password: password,
		DB:       db,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		logger.Warn("failed to ping Valkey for OIDC store, falling back to in-memory store", "addr", addr, "error", err)
		return NewMemoryOIDCStore()
	}
	return &valkeyOIDCStore{client: client, logger: logger}
}

func oidcStateKey(state string) string {
	return "oidc:state:" + state
}

func oidcTokenKey(sessionID string) string {
	return "oidc:tokens:" + sessionID
}

func (s *valkeyOIDCStore) SaveState(ctx context.Context, state string, binding *oidcStateBinding, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = oidcStateTTL
	}
	data, err := json.Marshal(binding)
	if err != nil {
		return err
	}
	return s.client.Set(ctx, oidcStateKey(state), data, ttl).Err()
}

func (s *valkeyOIDCStore) ConsumeState(ctx context.Context, state string) (*oidcStateBinding, bool) {
	key := oidcStateKey(state)
	// GETDEL is atomic: one-time use is enforced server-side so a captured
	// state cannot be replayed against the callback endpoint, even when two
	// callbacks race on the same state.
	val, err := s.client.GetDel(ctx, key).Result()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			s.logger.Warn("valkey error consuming OIDC state", "error", err)
		}
		return nil, false
	}
	var binding oidcStateBinding
	if err := json.Unmarshal([]byte(val), &binding); err != nil {
		return nil, false
	}
	return &binding, true
}

func (s *valkeyOIDCStore) SaveTokens(ctx context.Context, sessionID string, bundle *oidcTokenBundle, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = oidcTokenTTL
	}
	data, err := json.Marshal(bundle)
	if err != nil {
		return err
	}
	return s.client.Set(ctx, oidcTokenKey(sessionID), data, ttl).Err()
}

func (s *valkeyOIDCStore) Tokens(ctx context.Context, sessionID string) (*oidcTokenBundle, bool) {
	val, err := s.client.Get(ctx, oidcTokenKey(sessionID)).Result()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			s.logger.Warn("valkey error fetching OIDC token bundle", "error", err)
		}
		return nil, false
	}
	var bundle oidcTokenBundle
	if err := json.Unmarshal([]byte(val), &bundle); err != nil {
		s.logger.Error("failed to deserialize OIDC token bundle", "error", err)
		return nil, false
	}
	return &bundle, true
}

func (s *valkeyOIDCStore) DeleteTokens(ctx context.Context, sessionID string) {
	s.client.Del(ctx, oidcTokenKey(sessionID))
}

// --- PKCE helpers (RFC 7636) ---

// generatePKCEVerifier returns a high-entropy code verifier (43-128 chars
// from the unreserved character set).
func generatePKCEVerifier() (string, error) {
	b := make([]byte, oidcVerifierBytes)
	if _, err := crand.Read(b); err != nil {
		return "", fmt.Errorf("failed to generate PKCE verifier: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// pkceS256Challenge computes the S256 code challenge for a verifier.
func pkceS256Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// generateOIDCState returns a hex-encoded random CSRF state for the flow.
func generateOIDCState() (string, error) {
	b := make([]byte, oidcVerifierBytes)
	if _, err := crand.Read(b); err != nil {
		return "", fmt.Errorf("failed to generate OIDC state: %w", err)
	}
	return hex.EncodeToString(b), nil
}
