package customerbff

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/orange-cat-investments/oci/pkg/httputil"
	"github.com/orange-cat-investments/oci/pkg/session"
)

// handleOIDCLogin starts the ZITADEL OIDC Authorization Code + PKCE flow:
// it generates a one-time state and an S256 code challenge, persists the
// state-to-verifier binding server-side (Valkey in production), and redirects
// the browser to the ZITADEL authorization endpoint.
func (b *CustomerBFF) handleOIDCLogin(w http.ResponseWriter, r *http.Request) {
	cfg := b.oidcConfig
	if !cfg.Enabled() {
		httputil.WriteError(w, http.StatusServiceUnavailable, "OIDC identity provider is not configured")
		return
	}

	state, err := generateOIDCState()
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "failed to initialize login flow")
		return
	}
	verifier, err := generatePKCEVerifier()
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "failed to initialize login flow")
		return
	}

	redirectURI := cfg.redirectURIFor(r)

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := b.oidcStates.SaveState(ctx, state, &oidcStateBinding{CodeVerifier: verifier, RedirectURI: redirectURI}, oidcStateTTL); err != nil {
		b.log().Error("failed to persist OIDC login state", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "failed to initialize login flow")
		return
	}

	authorizeURL := cfg.authorizeURL(redirectURI, state, pkceS256Challenge(verifier))
	// Bind the one-time state to this browser with a short-lived cookie so
	// the callback is only accepted in the browser that initiated the flow
	// (login CSRF protection; the server-side state record alone cannot
	// prove which browser started the flow).
	setOIDCStateBindingCookie(w, state)
	http.Redirect(w, r, authorizeURL, http.StatusFound)
}

// oidcUserInfo holds the verified claims returned by the ZITADEL userinfo
// endpoint after a successful authorization code exchange.
type oidcUserInfo struct {
	Subject           string `json:"sub"`
	Email             string `json:"email"`
	Name              string `json:"name"`
	PreferredUsername string `json:"preferred_username"`
	EmailVerified     bool   `json:"email_verified"`
}

// handleOIDCCallback completes the Authorization Code + PKCE flow: it
// validates the one-time state, exchanges the authorization code for tokens
// at the ZITADEL token endpoint, fetches verified claims from userinfo,
// creates an opaque Customer BFF session, and stores the ZITADEL tokens
// exclusively server-side (Valkey). The browser only ever receives the
// opaque session cookie and CSRF cookie; no JWT is exposed to it.
func (b *CustomerBFF) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	cfg := b.oidcConfig
	if !cfg.Enabled() {
		httputil.WriteError(w, http.StatusServiceUnavailable, "OIDC identity provider is not configured")
		return
	}

	q := r.URL.Query()
	if authErr := q.Get("error"); authErr != "" {
		b.log().Warn("OIDC provider returned an error", "error", authErr)
		b.redirectWithAuthError(w, r, "provider_error")
		return
	}
	code := q.Get("code")
	state := q.Get("state")
	if code == "" || state == "" {
		httputil.WriteError(w, http.StatusBadRequest, "invalid OIDC callback: missing code or state")
		return
	}

	// Login CSRF protection: the callback must land in the same browser that
	// initiated the login. The state parameter has to match the short-lived
	// binding cookie set at the authorize redirect, otherwise an attacker
	// could plant their own callback URL in a victim's browser and log the
	// victim into the attacker's session. PKCE does not prevent this because
	// the verifier is supplied server-side.
	cookieState := oidcStateBindingFromRequest(r)
	bound := cookieState != "" && subtle.ConstantTimeCompare([]byte(cookieState), []byte(state)) == 1
	clearOIDCStateBindingCookies(w)
	if !bound {
		b.log().Warn("OIDC callback state does not match browser binding cookie", "state_fp", tokenFingerprintSafe(state))
		b.redirectWithAuthError(w, r, "invalid_state")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	binding, ok := b.oidcStates.ConsumeState(ctx, state)
	if !ok {
		b.log().Warn("OIDC callback with unknown or expired state", "state_fp", tokenFingerprintSafe(state))
		b.redirectWithAuthError(w, r, "invalid_state")
		return
	}

	tokens, err := b.exchangeOIDCCode(ctx, cfg, code, binding.CodeVerifier, binding.RedirectURI)
	if err != nil {
		b.log().Warn("OIDC code exchange failed", "error", err)
		b.redirectWithAuthError(w, r, "token_exchange_failed")
		return
	}

	claims, err := b.fetchOIDCUserInfo(ctx, cfg, tokens.AccessToken)
	if err != nil {
		b.log().Warn("OIDC userinfo fetch failed", "error", err)
		b.redirectWithAuthError(w, r, "userinfo_failed")
		return
	}
	if claims.Subject == "" {
		b.redirectWithAuthError(w, r, "userinfo_failed")
		return
	}

	custID := resolveOIDCCustomerID(claims, cfg.OrgDomain)
	name := strings.TrimSpace(claims.Name)
	if name == "" {
		name = claims.Subject
	}
	email := strings.TrimSpace(claims.Email)
	if email == "" {
		email = claims.Subject
	}

	sess, err := b.sessions.Create(custID, name, email)
	if err != nil {
		b.log().Error("failed to create customer session after OIDC login", "error", err)
		b.redirectWithAuthError(w, r, "session_failed")
		return
	}

	tokens.Subject = claims.Subject
	tokens.Email = email
	tokens.Name = name
	tokens.Username = claims.PreferredUsername
	if err := b.oidcTokens.SaveTokens(ctx, sess.SessionID, tokens, oidcTokenTTL); err != nil {
		// Fail closed: without server-side token storage the session cannot
		// be audited or refreshed, so drop it and reject the login.
		b.sessions.Delete(sess.SessionID)
		b.log().Error("failed to persist OIDC token bundle", "error", err)
		b.redirectWithAuthError(w, r, "token_store_failed")
		return
	}

	b.setCustomerSessionCookies(w, sess)
	if err := b.issueCSRFToken(w); err != nil {
		// Fail closed: without the double-submit CSRF cookie the session
		// cannot pass state-changing request validation, so drop it.
		b.sessions.Delete(sess.SessionID)
		b.log().Error("failed to issue CSRF token after OIDC login", "error", err)
		b.redirectWithAuthError(w, r, "csrf_token_failed")
		return
	}

	publicBase := strings.TrimRight(cfg.PublicURL, "/")
	if publicBase == "" {
		publicBase = "/"
	}
	http.Redirect(w, r, publicBase+"/?auth=success", http.StatusFound)
}

// exchangeOIDCCode performs the authorization code grant at the ZITADEL
// token endpoint using confidential-client secret basic auth plus the PKCE
// verifier and redirect URI bound to the original authorize request.
func (b *CustomerBFF) exchangeOIDCCode(ctx context.Context, cfg OIDCConfig, code, verifier, redirectURI string) (*oidcTokenBundle, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("code_verifier", verifier)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.tokenURL(), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("failed to build token request: %w", err)
	}
	cfg.applyIssuerHost(req)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(cfg.ClientID, cfg.ClientSecret)

	resp, err := b.oidcHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("token endpoint unreachable: %w", err)
	}
	defer drainAndClose(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("token endpoint returned status %d", resp.StatusCode)
	}

	var tokenResp struct {
		AccessToken  string `json:"access_token"`
		IDToken      string `json:"id_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tokenResp); err != nil {
		return nil, fmt.Errorf("failed to decode token response: %w", err)
	}
	if tokenResp.AccessToken == "" {
		return nil, fmt.Errorf("token response missing access_token")
	}

	expiresAt := time.Now().Add(time.Duration(tokenResp.ExpiresIn) * time.Second)
	if tokenResp.ExpiresIn <= 0 {
		expiresAt = time.Now().Add(oidcTokenTTL)
	}
	return &oidcTokenBundle{
		AccessToken:  tokenResp.AccessToken,
		IDToken:      tokenResp.IDToken,
		RefreshToken: tokenResp.RefreshToken,
		TokenType:    tokenResp.TokenType,
		ExpiresAt:    expiresAt,
	}, nil
}

// fetchOIDCUserInfo retrieves the verified claims for the exchanged access
// token. Claims are taken from the userinfo endpoint only (the token came
// directly from the IdP over TLS), never from an unverified JWT decode.
func (b *CustomerBFF) fetchOIDCUserInfo(ctx context.Context, cfg OIDCConfig, accessToken string) (*oidcUserInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.userinfoURL(), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to build userinfo request: %w", err)
	}
	cfg.applyIssuerHost(req)
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")

	resp, err := b.oidcHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("userinfo endpoint unreachable: %w", err)
	}
	defer drainAndClose(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("userinfo endpoint returned status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return nil, fmt.Errorf("failed to read userinfo response: %w", err)
	}
	var claims oidcUserInfo
	if err := json.Unmarshal(body, &claims); err != nil {
		return nil, fmt.Errorf("failed to decode userinfo response: %w", err)
	}
	return &claims, nil
}

// resolveOIDCCustomerID maps the authenticated ZITADEL identity onto the
// platform customer ID. The bootstrap seeds investor accounts with their
// canonical platform customer ID as the ZITADEL username (exposed as the
// OIDC preferred_username claim), so seeded investors keep their portfolios.
// A <uuid>@<domain> username is only unwrapped when the domain matches the
// configured orgDomain exactly; any other domain falls through to the
// subject, so an identity at a foreign domain cannot claim another
// customer's UUID. A bare UUID username is likewise only trusted when
// orgDomain is configured (provisioned in the BFF manifests): bootstrap
// seeds the canonical customer ID as the username, but ZITADEL usernames
// are unique only per organization, so an unconfigured deployment must
// not let a bare UUID claim another customer. Accounts with a non-UUID
// email username fall back to a UUID subject when available, and otherwise
// preserve the username/subject.
func resolveOIDCCustomerID(claims *oidcUserInfo, orgDomain string) string {
	sub := strings.TrimSpace(claims.Subject)
	if u := strings.TrimSpace(claims.PreferredUsername); u != "" {
		if orgDomain != "" {
			if _, err := uuid.Parse(u); err == nil {
				return u
			}
		}
		if local, domain, ok := strings.Cut(u, "@"); ok && strings.EqualFold(domain, strings.TrimSpace(orgDomain)) && orgDomain != "" {
			if _, err := uuid.Parse(local); err == nil {
				return local
			}
		}
		if _, err := uuid.Parse(sub); err == nil {
			return sub
		}
		return u
	}
	return sub
}

func (b *CustomerBFF) redirectWithAuthError(w http.ResponseWriter, r *http.Request, reason string) {
	cfg := b.oidcConfig
	base := strings.TrimRight(cfg.PublicURL, "/")
	if base == "" {
		base = "/"
	}
	http.Redirect(w, r, base+"/?auth_error="+url.QueryEscape(reason), http.StatusFound)
}

func drainAndClose(body io.ReadCloser) {
	_, _ = io.Copy(io.Discard, io.LimitReader(body, 32*1024))
	_ = body.Close()
}

// setOIDCStateBindingCookie binds the one-time OIDC flow state to the
// initiating browser via short-lived HttpOnly cookies. SameSite=Lax is
// required so the cookie rides the top-level callback navigation coming
// back from the IdP. The __Host-prefixed variant is always Secure
// (RFC 6265bis); the non-prefixed mirror keeps local HTTP development
// working, matching the customer session cookie convention.
func setOIDCStateBindingCookie(w http.ResponseWriter, state string) {
	maxAge := int(oidcStateTTL.Seconds())
	http.SetCookie(w, &http.Cookie{
		Name:     oidcStateCookieName,
		Value:    state,
		Path:     "/",
		HttpOnly: true,
		Secure:   false,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     "__Host-" + oidcStateCookieName,
		Value:    state,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
}

// clearOIDCStateBindingCookies expires the state binding cookies; the
// binding is single-use, so the callback consumes it regardless of whether
// the state itself validates.
func clearOIDCStateBindingCookies(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     oidcStateCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		MaxAge:   -1,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     "__Host-" + oidcStateCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		MaxAge:   -1,
	})
}

// oidcStateBindingFromRequest returns the browser-bound state value, if any
// (preferring the Secure __Host- variant, mirroring sessionFromRequest).
func oidcStateBindingFromRequest(r *http.Request) string {
	if c, err := r.Cookie("__Host-" + oidcStateCookieName); err == nil && c.Value != "" {
		return c.Value
	}
	if c, err := r.Cookie(oidcStateCookieName); err == nil && c.Value != "" {
		return c.Value
	}
	return ""
}

// tokenFingerprintSafe returns a short non-reversible fingerprint for logs
// (CWE-532: never log full state/token values).
func tokenFingerprintSafe(token string) string {
	if len(token) <= 8 {
		return "..."
	}
	return token[:8] + "..."
}

// setCustomerSessionCookies writes the opaque session cookies. Both are
// Secure: the __Host-prefixed cookie per RFC 6265bis, and the legacy
// non-prefixed mirror (employee BFF convention) because the edge gateway
// also listens on plaintext HTTP :80 and the middleware accepts the legacy
// cookie as an auth fallback -- an unflagged bearer credential there could
// leak over plaintext HTTP and defeat the __Host- protection.
func (b *CustomerBFF) setCustomerSessionCookies(w http.ResponseWriter, sess *CustomerSession) {
	http.SetCookie(w, &http.Cookie{
		Name:     "customer_session",
		Value:    sess.SessionID,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		Expires:  sess.ExpiresAt,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     "__Host-customer-session",
		Value:    sess.SessionID,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		Expires:  sess.ExpiresAt,
	})
}

func (b *CustomerBFF) clearCustomerSessionCookies(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     "customer_session",
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		MaxAge:   -1,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     "__Host-customer-session",
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		MaxAge:   -1,
	})
}

// issueCSRFToken mints a fresh double-submit CSRF token and writes the
// Secure, JS-readable cookie plus the response header echo.
func (b *CustomerBFF) issueCSRFToken(w http.ResponseWriter) error {
	csrfToken, err := session.GenerateRandomToken(16)
	if err != nil {
		return err
	}
	session.SetCSRFCookie(w, "csrf_token", csrfToken)
	w.Header().Set("X-CSRF-Token", csrfToken)
	return nil
}

// sessionFromRequest resolves the session attached to the request cookies
// without requiring the auth middleware (used by logout endpoints).
func (b *CustomerBFF) sessionFromRequest(r *http.Request) *CustomerSession {
	var token string
	if c, err := r.Cookie("__Host-customer-session"); err == nil && c.Value != "" {
		token = c.Value
	} else if c, err := r.Cookie("customer_session"); err == nil && c.Value != "" {
		token = c.Value
	}
	if token == "" {
		return nil
	}
	sess, ok := b.sessions.Get(token)
	if !ok {
		return nil
	}
	return sess
}
