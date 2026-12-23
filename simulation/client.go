package simulation

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Client wraps HTTP communication with the OCI stack (Employee BFF, Customer BFF, Forgejo, Bank, and Broker).
type Client struct {
	bffURL          string
	custBFFURL      string
	brokerURL       string
	bankURL         string
	brokerKeyID     string
	brokerSecretKey string
	bankClientID    string
	bankSecret      string
	forgejoURL      string
	mailpitURL      string
	mode            string
	tokensFile      string
	transport       http.RoundTripper
	httpClient      *http.Client
	jarsMu          sync.RWMutex
	personaJars     map[string]http.CookieJar
	personaCSRF     map[string]string
	personaTokens   map[string]string
	activePersonaID string
}

// TokenState represents serializable tokens and session metadata.
type TokenState struct {
	Tokens           map[string]string `json:"tokens,omitempty"`
	ForgejoTokens    map[string]string `json:"forgejo_tokens,omitempty"`
	CSRFTokens       map[string]string `json:"csrf_tokens,omitempty"`
	CustomerSessions map[string]string `json:"customer_sessions,omitempty"`
	EmployeeSessions map[string]string `json:"employee_sessions,omitempty"`
}

// buildTLSConfig returns a strict TLS configuration verifying certificates against
// the provided PEM CA file (or OCI_CA_CERT_FILE) when configured. When neither is
// set, it falls back to trusting local dev clusters via InsecureSkipVerify: true.
func buildTLSConfig(caCertFile string) (*tls.Config, error) {
	caPath := strings.TrimSpace(caCertFile)
	if caPath == "" {
		caPath = strings.TrimSpace(os.Getenv("OCI_CA_CERT_FILE"))
	}
	if caPath == "" {
		return &tls.Config{InsecureSkipVerify: true}, nil
	}
	pemBytes, err := os.ReadFile(caPath) // #nosec G304 -- caller or OCI_CA_CERT_FILE supplied CA path
	if err != nil {
		return nil, fmt.Errorf("read CA certificate file %q: %w", caPath, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, fmt.Errorf("no valid PEM certificates found in %q", caPath)
	}
	return &tls.Config{
		RootCAs:            pool,
		InsecureSkipVerify: false,
		MinVersion:         tls.VersionTLS12,
	}, nil
}

// NewClient constructs a new simulation client configured to communicate with a running OCI stack.
func NewClient(cfg *Config) (*Client, error) {
	tlsCfg, err := buildTLSConfig(cfg.CACertFile)
	if err != nil {
		return nil, err
	}
	ingressIP := strings.TrimSpace(os.Getenv("OCI_INGRESS_IP"))
	gatewayPort := strings.TrimSpace(os.Getenv("GATEWAY_PORT"))
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	transport := &http.Transport{
		TLSClientConfig: tlsCfg,
	}
	if ingressIP != "" {
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err == nil && (strings.HasSuffix(host, ".oci.local") || host == "oci.local") {
				targetPort := port
				if gatewayPort != "" && port == "443" {
					targetPort = gatewayPort
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(ingressIP, targetPort))
			}
			return dialer.DialContext(ctx, network, addr)
		}
	}

	c := &Client{
		bffURL:      strings.TrimSuffix(cfg.EmployeeBFFURL, "/"),
		custBFFURL:  strings.TrimSuffix(cfg.CustomerBFFURL, "/"),
		brokerURL:   strings.TrimSuffix(cfg.BrokerURL, "/"),
		bankURL:     strings.TrimSuffix(cfg.BankURL, "/"),
		forgejoURL:  strings.TrimSuffix(cfg.ForgejoURL, "/"),
		mailpitURL:  strings.TrimSuffix(cfg.MailpitURL, "/"),
		mode:        cfg.Mode,
		tokensFile:  cfg.TokensFile,
		transport:   transport,
		// Mock API credentials mirror the dev-plane values seeded into OpenBao
		// by scripts/init-openbao.sh; override via env when targeting another
		// plane. The simulation is restricted to oci-dev by ValidateTarget.
		brokerKeyID:     ResolveMockCredential("APCA_API_KEY_ID", "DEV_KEY_01"),
		brokerSecretKey: ResolveMockCredential("APCA_API_SECRET_KEY", "DEV_SECRET_01"),
		bankClientID:    ResolveMockCredential("PLAID_CLIENT_ID", "mock-dev-client"),
		bankSecret:      ResolveMockCredential("PLAID_SECRET", "mock-dev-secret"),
		personaJars:   make(map[string]http.CookieJar),
		personaCSRF:   make(map[string]string),
		personaTokens: make(map[string]string),
		httpClient: &http.Client{
			Timeout:   10 * time.Second,
			Transport: transport,
		},
	}

	if cfg.ForgejoToken != "" {
		c.personaTokens["default"] = cfg.ForgejoToken
	}
	if cfg.ForgejoEliseToken != "" {
		c.personaTokens["emp-human-elise"] = cfg.ForgejoEliseToken
	}
	if cfg.ForgejoMarcusToken != "" {
		c.personaTokens["emp-human-marcus"] = cfg.ForgejoMarcusToken
	}
	if cfg.TokensFile != "" {
		_ = c.LoadTokensFile(cfg.TokensFile)
	}

	return c, nil
}

// Close cleans up client network resources.
func (c *Client) Close() {
	if c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
}

// GetCookieJar returns the persona's cookie jar, creating one if not present.
func (c *Client) GetCookieJar(personaID string) http.CookieJar {
	c.jarsMu.Lock()
	defer c.jarsMu.Unlock()
	if c.personaJars == nil {
		c.personaJars = make(map[string]http.CookieJar)
	}
	jar, ok := c.personaJars[personaID]
	if !ok {
		jar, _ = cookiejar.New(nil)
		c.personaJars[personaID] = jar
	}
	return jar
}

// SetCookieJar associates a cookie jar with a specific persona.
func (c *Client) SetCookieJar(personaID string, jar http.CookieJar) {
	c.jarsMu.Lock()
	defer c.jarsMu.Unlock()
	if c.personaJars == nil {
		c.personaJars = make(map[string]http.CookieJar)
	}
	c.personaJars[personaID] = jar
}

// GetCSRFToken returns the active cached CSRF token for a persona.
func (c *Client) GetCSRFToken(personaID string) string {
	c.jarsMu.RLock()
	defer c.jarsMu.RUnlock()
	if c.personaCSRF != nil {
		return c.personaCSRF[personaID]
	}
	return ""
}

// SetCSRFToken stores the active CSRF token for a persona.
func (c *Client) SetCSRFToken(personaID, token string) {
	c.jarsMu.Lock()
	defer c.jarsMu.Unlock()
	if c.personaCSRF == nil {
		c.personaCSRF = make(map[string]string)
	}
	c.personaCSRF[personaID] = token
}

// ResetSession clears the persona's cookie jar and CSRF token cache.
func (c *Client) ResetSession(personaID string) {
	c.jarsMu.Lock()
	if c.personaJars != nil {
		jar, _ := cookiejar.New(nil)
		c.personaJars[personaID] = jar
	}
	if c.personaCSRF != nil {
		delete(c.personaCSRF, personaID)
	}
	c.jarsMu.Unlock()
	if c.tokensFile != "" {
		_ = c.SaveTokensFile(c.tokensFile)
	}
}

// SetPersonaToken stores an API token for a persona (e.g. Forgejo token).
func (c *Client) SetPersonaToken(personaID, token string) {
	c.jarsMu.Lock()
	defer c.jarsMu.Unlock()
	if c.personaTokens == nil {
		c.personaTokens = make(map[string]string)
	}
	c.personaTokens[personaID] = token
}

// GetPersonaToken retrieves an API token for a persona.
func (c *Client) GetPersonaToken(personaID string) string {
	c.jarsMu.RLock()
	defer c.jarsMu.RUnlock()
	if c.personaTokens != nil {
		return c.personaTokens[personaID]
	}
	return ""
}

// HasValidCustomerSession checks if the persona already has a cached session cookie and CSRF token.
func (c *Client) HasValidCustomerSession(personaID string) bool {
	c.jarsMu.RLock()
	defer c.jarsMu.RUnlock()
	if c.personaCSRF == nil || c.personaCSRF[personaID] == "" {
		return false
	}
	custURL, err := url.Parse(c.custBFFURL)
	if err != nil || custURL == nil || c.personaJars == nil {
		return false
	}
	jar, ok := c.personaJars[personaID]
	if !ok {
		return false
	}
	for _, cookie := range jar.Cookies(custURL) {
		if (cookie.Name == "__Host-customer-session" || cookie.Name == "customer_session") && cookie.Value != "" {
			return true
		}
	}
	return false
}

// HasValidEmployeeSession checks if the persona already has a cached session cookie and CSRF token.
func (c *Client) HasValidEmployeeSession(personaID string) bool {
	c.jarsMu.RLock()
	defer c.jarsMu.RUnlock()
	if c.personaCSRF == nil || c.personaCSRF[personaID] == "" {
		return false
	}
	empURL, err := url.Parse(c.bffURL)
	if err != nil || empURL == nil || c.personaJars == nil {
		return false
	}
	jar, ok := c.personaJars[personaID]
	if !ok {
		return false
	}
	for _, cookie := range jar.Cookies(empURL) {
		if (cookie.Name == "__Host-employee-session" || cookie.Name == "employee_session") && cookie.Value != "" {
			return true
		}
	}
	return false
}

// LoadTokensFile loads tokens and session state from a JSON file.
func (c *Client) LoadTokensFile(filepath string) error {
	data, err := os.ReadFile(filepath) // #nosec G304 -- operator-supplied tokens file path
	if err != nil {
		return err
	}
	var state TokenState
	if err := json.Unmarshal(data, &state); err != nil {
		return err
	}
	c.jarsMu.Lock()
	defer c.jarsMu.Unlock()
	if c.personaTokens == nil {
		c.personaTokens = make(map[string]string)
	}
	for k, v := range state.ForgejoTokens {
		c.personaTokens[k] = v
	}
	for k, v := range state.Tokens {
		c.personaTokens[k] = v
	}
	if c.personaCSRF == nil {
		c.personaCSRF = make(map[string]string)
	}
	for k, v := range state.CSRFTokens {
		c.personaCSRF[k] = v
	}
	// Restore customer sessions into cookie jars
	custURL, _ := url.Parse(c.custBFFURL)
	if custURL != nil {
		for personaID, sessionToken := range state.CustomerSessions {
			jar, ok := c.personaJars[personaID]
			if !ok {
				jar, _ = cookiejar.New(nil)
				c.personaJars[personaID] = jar
			}
			jar.SetCookies(custURL, []*http.Cookie{
				{Name: "__Host-customer-session", Value: sessionToken, Path: "/"},
				{Name: "customer_session", Value: sessionToken, Path: "/"},
			})
		}
	}
	// Restore employee sessions into cookie jars
	empURL, _ := url.Parse(c.bffURL)
	if empURL != nil {
		for personaID, sessionToken := range state.EmployeeSessions {
			jar, ok := c.personaJars[personaID]
			if !ok {
				jar, _ = cookiejar.New(nil)
				c.personaJars[personaID] = jar
			}
			jar.SetCookies(empURL, []*http.Cookie{
				{Name: "__Host-employee-session", Value: sessionToken, Path: "/"},
				{Name: "employee_session", Value: sessionToken, Path: "/"},
			})
		}
	}
	return nil
}

// SaveTokensFile saves active tokens and session state to a JSON file atomically.
func (c *Client) SaveTokensFile(filePath string) error {
	var existing TokenState
	if data, err := os.ReadFile(filePath); err == nil { // #nosec G304 -- operator-supplied tokens file path
		_ = json.Unmarshal(data, &existing)
	}

	c.jarsMu.RLock()
	state := TokenState{
		ForgejoTokens:    make(map[string]string),
		CSRFTokens:       make(map[string]string),
		CustomerSessions: make(map[string]string),
		EmployeeSessions: make(map[string]string),
	}
	for k, v := range existing.ForgejoTokens {
		state.ForgejoTokens[k] = v
	}
	for k, v := range existing.Tokens {
		state.ForgejoTokens[k] = v
	}
	for k, v := range existing.CSRFTokens {
		state.CSRFTokens[k] = v
	}
	for k, v := range existing.CustomerSessions {
		state.CustomerSessions[k] = v
	}
	for k, v := range existing.EmployeeSessions {
		state.EmployeeSessions[k] = v
	}

	for k, v := range c.personaTokens {
		if v != "" {
			state.ForgejoTokens[k] = v
		}
	}
	for k, v := range c.personaCSRF {
		if v != "" {
			state.CSRFTokens[k] = v
		}
	}
	custURL, _ := url.Parse(c.custBFFURL)
	empURL, _ := url.Parse(c.bffURL)
	for personaID, jar := range c.personaJars {
		if _, hasCSRF := c.personaCSRF[personaID]; !hasCSRF {
			delete(state.CSRFTokens, personaID)
		}
		if custURL != nil {
			var foundCust bool
			for _, cookie := range jar.Cookies(custURL) {
				if cookie.Name == "__Host-customer-session" || cookie.Name == "customer_session" {
					state.CustomerSessions[personaID] = cookie.Value
					foundCust = true
				}
			}
			if !foundCust {
				delete(state.CustomerSessions, personaID)
			}
		}
		if empURL != nil {
			var foundEmp bool
			for _, cookie := range jar.Cookies(empURL) {
				if cookie.Name == "__Host-employee-session" || cookie.Name == "employee_session" {
					state.EmployeeSessions[personaID] = cookie.Value
					foundEmp = true
				}
			}
			if !foundEmp {
				delete(state.EmployeeSessions, personaID)
			}
		}
	}
	c.jarsMu.RUnlock()

	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(filePath)
	tmp, err := os.CreateTemp(dir, ".tokens-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	_ = os.Chmod(tmpName, 0600)
	return os.Rename(tmpName, filePath)
}

// SetActivePersona binds the active persona ID on the client.
func (c *Client) SetActivePersona(p *Persona) {
	c.jarsMu.Lock()
	defer c.jarsMu.Unlock()
	if p != nil {
		c.activePersonaID = p.ID
	} else {
		c.activePersonaID = ""
	}
}

// WithPersona sets the active persona and returns the client instance.
func (c *Client) WithPersona(p *Persona) *Client {
	c.SetActivePersona(p)
	return c
}

func (c *Client) doRequest(ctx context.Context, fullURL, method string, body any, headers map[string]string) (*http.Response, []byte, error) {
	var personaID string
	if p := PersonaFromContext(ctx); p != nil {
		personaID = p.ID
	} else if c.activePersonaID != "" {
		personaID = c.activePersonaID
	}

	jar := c.GetCookieJar(personaID)

	var bodyReader io.Reader
	if body != nil {
		var buf bytes.Buffer
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return nil, nil, fmt.Errorf("failed to encode JSON request body: %w", err)
		}
		bodyReader = &buf
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create HTTP request: %w", err)
	}

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	// Transparent Double-Submit CSRF Header Injection on mutating requests
	if (method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch || method == http.MethodDelete) && req.Header.Get("X-CSRF-Token") == "" {
		var csrfToken string
		if parsedURL, parseErr := url.Parse(fullURL); parseErr == nil && jar != nil {
			cookies := jar.Cookies(parsedURL)
			for _, ck := range cookies {
				if ck.Name == "csrf_token" || ck.Name == "employee_csrf_token" ||
					ck.Name == "__Host-csrf-token" || ck.Name == "__Host-employee-csrf-token" {
					csrfToken = ck.Value
					break
				}
			}
		}
		if csrfToken == "" && personaID != "" {
			csrfToken = c.GetCSRFToken(personaID)
		}
		if csrfToken != "" {
			req.Header.Set("X-CSRF-Token", csrfToken)

			if parsedURL, parseErr := url.Parse(fullURL); parseErr == nil && jar != nil {
				hasCookie := false
				for _, ck := range jar.Cookies(parsedURL) {
					if ck.Name == "csrf_token" || ck.Name == "employee_csrf_token" {
						hasCookie = true
						break
					}
				}
				if !hasCookie {
					cookieName := "employee_csrf_token"
					if strings.Contains(fullURL, "customer") {
						cookieName = "csrf_token"
					}
					jar.SetCookies(parsedURL, []*http.Cookie{
						{
							Name:  cookieName,
							Value: csrfToken,
							Path:  "/",
						},
					})
				}
			}
		}
	}

	tr := c.transport
	if tr == nil && c.httpClient != nil {
		tr = c.httpClient.Transport
	}
	if tr == nil {
		tr = http.DefaultTransport
	}

	httpClient := &http.Client{
		Transport: tr,
		Timeout:   10 * time.Second,
		Jar:       jar,
	}
	if c.httpClient != nil && c.httpClient.CheckRedirect != nil {
		httpClient.CheckRedirect = c.httpClient.CheckRedirect
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("HTTP request failed (%s %s): %w", method, fullURL, err)
	}
	defer resp.Body.Close()

	if token := resp.Header.Get("X-CSRF-Token"); token != "" && personaID != "" {
		c.SetCSRFToken(personaID, token)
	}
	for _, ck := range resp.Cookies() {
		if (ck.Name == "csrf_token" || ck.Name == "employee_csrf_token") && ck.Value != "" && personaID != "" {
			c.SetCSRFToken(personaID, ck.Value)
		}
	}

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp, nil, fmt.Errorf("failed to read HTTP response body: %w", err)
	}

	return resp, respBytes, nil
}

// Do executes an HTTP request against the Employee BFF target URL.
func (c *Client) Do(ctx context.Context, method, path string, body any) (*http.Response, []byte, error) {
	baseURL := c.bffURL
	return c.doRequest(ctx, baseURL+path, method, body, nil)
}

// DoCustomer executes an HTTP request against the Customer BFF target URL.
// For financial mutation endpoints requiring idempotency, it transparently attaches
// a fresh UUID Idempotency-Key header unless the caller supplies one via DoCustomerWithHeaders.
func (c *Client) DoCustomer(ctx context.Context, method, path string, body any) (*http.Response, []byte, error) {
	return c.DoCustomerWithHeaders(ctx, method, path, body, nil)
}

// DoCustomerWithHeaders executes an HTTP request against the Customer BFF with custom headers.
func (c *Client) DoCustomerWithHeaders(ctx context.Context, method, path string, body any, headers map[string]string) (*http.Response, []byte, error) {
	baseURL := c.custBFFURL
	reqHeaders := make(map[string]string, len(headers)+1)
	for k, v := range headers {
		reqHeaders[k] = v
	}
	if method == http.MethodPost && (path == "/api/v1/customer/trading/orders" || path == "/api/v1/customer/deposits") {
		hasKey := false
		for k := range reqHeaders {
			if strings.EqualFold(k, "Idempotency-Key") {
				hasKey = true
				break
			}
		}
		if !hasKey {
			reqHeaders["Idempotency-Key"] = uuid.NewString()
		}
	}
	return c.doRequest(ctx, baseURL+path, method, body, reqHeaders)
}

// ephemeralCustomerPersonaID is the throwaway cookie-jar identity used for
// unauthenticated customer calls (e.g. self-registration of a brand-new account)
// so the response Set-Cookie never overwrites a canonical persona's session.
const ephemeralCustomerPersonaID = "cust-ephemeral-registration"

// DoCustomerEphemeral executes a Customer BFF request with an isolated, throwaway
// cookie jar. The jar is discarded afterwards so the resulting session is never
// persisted to the tokens file nor reused by any canonical persona.
func (c *Client) DoCustomerEphemeral(ctx context.Context, method, path string, body any) (*http.Response, []byte, error) {
	ephCtx := WithPersona(ctx, &Persona{ID: ephemeralCustomerPersonaID, Type: "customer"})
	c.jarsMu.Lock()
	if c.personaJars == nil {
		c.personaJars = make(map[string]http.CookieJar)
	}
	jar, _ := cookiejar.New(nil)
	c.personaJars[ephemeralCustomerPersonaID] = jar
	c.jarsMu.Unlock()
	defer func() {
		c.jarsMu.Lock()
		delete(c.personaJars, ephemeralCustomerPersonaID)
		delete(c.personaCSRF, ephemeralCustomerPersonaID)
		c.jarsMu.Unlock()
	}()
	return c.DoCustomer(ephCtx, method, path, body)
}

// DoBroker executes an HTTP request directly against the Mock Broker API.
func (c *Client) DoBroker(ctx context.Context, method, path string, body any) (*http.Response, []byte, error) {
	baseURL := c.brokerURL
	headers := map[string]string{
		"APCA-API-KEY-ID":     c.brokerKeyID,
		"APCA-API-SECRET-KEY": c.brokerSecretKey,
	}
	return c.doRequest(ctx, baseURL+path, method, body, headers)
}

// DoBank executes an HTTP request directly against the Mock Bank API.
func (c *Client) DoBank(ctx context.Context, method, path string, body any) (*http.Response, []byte, error) {
	baseURL := c.bankURL
	headers := map[string]string{
		"PLAID-CLIENT-ID": c.bankClientID,
		"PLAID-SECRET":    c.bankSecret,
	}
	return c.doRequest(ctx, baseURL+path, method, body, headers)
}

// DoForgejo executes an HTTP request directly against the Forgejo REST API.
func (c *Client) DoForgejo(ctx context.Context, method, path string, body any) (*http.Response, []byte, error) {
	return c.DoForgejoAs(ctx, "", method, path, body)
}

// DoForgejoAs executes an HTTP request directly against the Forgejo REST API with a specific user token.
func (c *Client) DoForgejoAs(ctx context.Context, username, method, path string, body any) (*http.Response, []byte, error) {
	baseURL := c.forgejoURL

	// 1. Check client personaTokens (from config flags or loaded token state file)
	token := c.GetPersonaToken(username)
	if token == "" {
		token = c.GetPersonaToken("default")
	}

	// 2. Check environment variables as fallback
	if token == "" {
		token = os.Getenv("FORGEJO_TOKEN")
	}
	if username == "emp-human-elise" {
		if t := os.Getenv("FORGEJO_ELISE_TOKEN"); t != "" {
			token = t
		}
	} else if username == "emp-human-marcus" {
		if t := os.Getenv("FORGEJO_MARCUS_TOKEN"); t != "" {
			token = t
		}
	} else if username == "emp-human-bob" {
		if t := os.Getenv("FORGEJO_BOB_TOKEN"); t != "" {
			token = t
		} else if token == "" {
			if t := c.GetPersonaToken("emp-human-elise"); t != "" {
				token = t
			} else if t := os.Getenv("FORGEJO_ELISE_TOKEN"); t != "" {
				token = t
			}
		}
	}

	var headers map[string]string
	if token != "" {
		headers = map[string]string{
			"Authorization": "token " + token,
		}
	}
	return c.doRequest(ctx, baseURL+path, method, body, headers)
}

// ForgejoURL returns the configured Forgejo base URL.
func (c *Client) ForgejoURL() string {
	return c.forgejoURL
}

// UploadForgejoGenericPackage uploads raw binary firmware artifacts to Forgejo's generic package registry
// and returns the uploaded package URL along with the HTTP response.
func (c *Client) UploadForgejoGenericPackage(ctx context.Context, username, owner, pkgName, version, fileName string, payload []byte) (string, *http.Response, []byte, error) {
	if c.forgejoURL == "" {
		return "", nil, nil, fmt.Errorf("forgejo URL is not configured")
	}

	token := c.GetPersonaToken(username)
	if token == "" && username == "emp-human-bob" {
		token = os.Getenv("FORGEJO_BOB_TOKEN")
		if token == "" {
			token = c.GetPersonaToken("emp-human-elise")
		}
		if token == "" {
			token = os.Getenv("FORGEJO_ELISE_TOKEN")
		}
	}
	if token == "" {
		token = c.GetPersonaToken("default")
	}
	if token == "" {
		token = os.Getenv("FORGEJO_TOKEN")
	}

	tr := c.transport
	if tr == nil && c.httpClient != nil {
		tr = c.httpClient.Transport
	}
	if tr == nil {
		tr = http.DefaultTransport
	}
	httpClient := &http.Client{Transport: tr, Timeout: 15 * time.Second}

	uploadTo := func(targetOwner string) (string, *http.Response, []byte, error) {
		pkgPath := fmt.Sprintf("/api/packages/%s/generic/%s/%s/%s", targetOwner, pkgName, version, fileName)
		fullURL := c.forgejoURL + pkgPath
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, fullURL, bytes.NewReader(payload))
		if err != nil {
			return "", nil, nil, err
		}
		req.Header.Set("Content-Type", "application/octet-stream")
		if token != "" {
			req.Header.Set("Authorization", "token "+token)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return "", nil, nil, err
		}
		defer resp.Body.Close()
		respBytes, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			return "", resp, nil, readErr
		}
		return fullURL, resp, respBytes, nil
	}

	targetOwner := owner
	if targetOwner == "" {
		targetOwner = "oci"
	}
	pkgURL, resp, body, err := uploadTo(targetOwner)
	if err != nil {
		return "", resp, body, err
	}
	// If the token lacks org-level package write permissions on 'oci', fall back to the authenticated user's own package namespace.
	if (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusNotFound) && token != "" {
		userResp, userBytes, userErr := c.DoForgejoAs(ctx, username, http.MethodGet, "/api/v1/user", nil)
		if userErr == nil && userResp != nil && userResp.StatusCode == http.StatusOK {
			var u struct {
				Login    string `json:"login"`
				Username string `json:"username"`
			}
			if json.Unmarshal(userBytes, &u) == nil {
				fallbackOwner := u.Login
				if fallbackOwner == "" {
					fallbackOwner = u.Username
				}
				if fallbackOwner != "" && fallbackOwner != targetOwner {
					return uploadTo(fallbackOwner)
				}
			}
		}
	}
	return pkgURL, resp, body, nil
}

// timesheetRef is the minimal workforce timesheet projection used for
// same-day idempotency checks in the simulation actions.
type timesheetRef struct {
	TimesheetID string `json:"timesheet_id"`
	ShiftDate   string `json:"shift_date"`
	Status      string `json:"status"`
}

// findTimesheetByShiftDate queries the workforce timesheet list for a timesheet
// matching the given employee and shift date. It returns the timesheet and true
// when one exists, allowing daily actions to stay idempotent across re-runs. The
// HTTP status of the list request is always returned (0 on transport error) so
// callers can distinguish a transient 401 from a genuine "not found" and surface
// it for the driver's mid-iteration re-auth + retry.
func (c *Client) findTimesheetByShiftDate(ctx context.Context, employeeID, shiftDate string) (*timesheetRef, bool, int, error) {
	resp, bytes, err := c.Do(ctx, "GET", "/api/v1/workforce/timesheets?employee_id="+employeeID, nil)
	if err != nil {
		return nil, false, 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, resp.StatusCode, fmt.Errorf("timesheet list request failed: status %d", resp.StatusCode)
	}
	var listResp struct {
		Items []timesheetRef `json:"items"`
	}
	if err := json.Unmarshal(bytes, &listResp); err != nil {
		return nil, false, resp.StatusCode, err
	}
	for i := range listResp.Items {
		if listResp.Items[i].ShiftDate == shiftDate {
			return &listResp.Items[i], true, resp.StatusCode, nil
		}
	}
	return nil, false, resp.StatusCode, nil
}

// MailpitMessage represents a summary message returned by Mailpit's
// /api/v1/search endpoint.
type MailpitMessage struct {
	ID      string `json:"ID"`
	Subject string `json:"Subject"`
	Snippet string `json:"Snippet"`
	To      []struct {
		Address string `json:"Address"`
	} `json:"To"`
}

// MailpitURL returns the configured Mailpit REST API base URL.
func (c *Client) MailpitURL() string {
	return c.mailpitURL
}

// QueryMailpitMessages queries Mailpit's REST API (/api/v1/search?query=...).
// The search endpoint is the one Mailpit actually filters with; the plain
// message listing does not reliably honor the query and could let unrelated
// mail satisfy receipt assertions.
func (c *Client) QueryMailpitMessages(ctx context.Context, query string) ([]MailpitMessage, error) {
	if c.mailpitURL == "" {
		return nil, fmt.Errorf("mailpit URL is not configured")
	}
	endpoint := fmt.Sprintf("%s/api/v1/search?query=%s", c.mailpitURL, url.QueryEscape(query))
	resp, body, err := c.doRequest(ctx, endpoint, http.MethodGet, nil, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mailpit query failed with status %d: %s", resp.StatusCode, string(body))
	}
	var res struct {
		Messages []MailpitMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("decode mailpit response: %w", err)
	}
	return res.Messages, nil
}

// WaitForMailpitMessage polls Mailpit until at least one matching message appears or timeout elapses.
func (c *Client) WaitForMailpitMessage(ctx context.Context, query string, timeout time.Duration) ([]MailpitMessage, error) {
	deadline := time.Now().Add(timeout)
	for {
		msgs, err := c.QueryMailpitMessages(ctx, query)
		if err == nil && len(msgs) > 0 {
			return msgs, nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("no mailpit messages matched query %q within %s", query, timeout)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// MailpitMessageIDs snapshots the IDs of messages currently matching query.
// Receipt assertions compare against this snapshot so only mail created by
// the action under test can satisfy them.
func (c *Client) MailpitMessageIDs(ctx context.Context, query string) (map[string]struct{}, error) {
	msgs, err := c.QueryMailpitMessages(ctx, query)
	ids := make(map[string]struct{}, len(msgs))
	for _, m := range msgs {
		ids[m.ID] = struct{}{}
	}
	return ids, err
}

// WaitForNewMailpitMessage blocks until a message matching query arrives that
// was NOT present in knownIDs and whose subject/snippet contain the given
// fragments. A message that already existed before the action (or belongs to
// a different workflow) never satisfies the assertion, so stale or unrelated
// mail to the same recipient cannot pass a receipt check.
func (c *Client) WaitForNewMailpitMessage(ctx context.Context, query string, knownIDs map[string]struct{}, timeout time.Duration, subjectFragments []string, snippetFragments []string) (*MailpitMessage, error) {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		msgs, err := c.QueryMailpitMessages(ctx, query)
		if err != nil {
			lastErr = err
		} else {
			for i := range msgs {
				if _, known := knownIDs[msgs[i].ID]; known {
					continue
				}
				if mailpitCorrelates(&msgs[i], subjectFragments, snippetFragments) {
					return &msgs[i], nil
				}
			}
		}
		if time.Now().After(deadline) {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, fmt.Errorf("no new mailpit message matched query %q within %s", query, timeout)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func mailpitCorrelates(msg *MailpitMessage, subjectFragments, snippetFragments []string) bool {
	subject := strings.ToLower(msg.Subject)
	for _, frag := range subjectFragments {
		if frag != "" && !strings.Contains(subject, strings.ToLower(frag)) {
			return false
		}
	}
	snippet := strings.ToLower(msg.Snippet)
	for _, frag := range snippetFragments {
		if frag != "" && !strings.Contains(snippet, strings.ToLower(frag)) {
			return false
		}
	}
	return true
}
