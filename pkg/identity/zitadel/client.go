// Package zitadel encapsulates the ZITADEL identity provider Management /
// User v2beta HTTP API (ZITADEL OSS v2.48 surface: POST /v2beta/users/human).
//
// It is the only package allowed to reference ZITADEL management endpoints.
// Consumers (customer BLL) hold a *Client and call CreateHumanUser; a nil
// client means identity provisioning is unconfigured and callers fall back
// to session-only onboarding.
package zitadel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

// Env var names (projected into the customer BLL from OpenBao via
// External Secrets Operator): base URL of the ZITADEL instance (cluster
// FQDN or public issuer), the organization the human users are created in,
// the instance domain used for Host-header routing, and a service-account
// personal access token with user.write permission on that organization.
const (
	EnvManagementBaseURL      = "ZITADEL_MANAGEMENT_BASE_URL"
	EnvOrganizationID         = "ZITADEL_ORG_ID"
	EnvInstanceDomain         = "ZITADEL_MANAGEMENT_INSTANCE_DOMAIN"
	EnvManagementToken        = "ZITADEL_MANAGEMENT_TOKEN"
)

// Client handles communication with the ZITADEL User v2beta API.
type Client struct {
	baseURL        string
	organizationID string
	instanceDomain string
	token          string
	httpClient     *http.Client
}

// APIError represents a non-2xx response from the ZITADEL API. ZITADEL maps
// gRPC status to JSON in the google.rpc.Status shape: {"code": 6,
// "message": "..."} where code is the numeric gRPC code (6 = ALREADY_EXISTS,
// 16 = UNAUTHENTICATED, 7 = PERMISSION_DENIED, ...).
type APIError struct {
	StatusCode int
	Code       int
	Message    string
}

// IsConflict reports whether the error is an ALREADY_EXISTS (HTTP 409,
// gRPC code 6) upstream error, e.g. a duplicate username or user ID.
func (e *APIError) IsConflict() bool {
	return e.StatusCode == http.StatusConflict || e.Code == 6
}

// IsUnauthenticated reports whether the error is an UNAUTHENTICATED
// (HTTP 401, gRPC code 16) upstream error, e.g. an expired or revoked PAT.
func (e *APIError) IsUnauthenticated() bool {
	return e.StatusCode == http.StatusUnauthorized || e.Code == 16
}

func (e *APIError) Error() string {
	return fmt.Sprintf("zitadel API error (%d, code=%d): %s", e.StatusCode, e.Code, e.Message)
}

// CreateHumanUserParams carries the fields of a new investor identity.
// Username follows the platform contract: the canonical customer ID, which
// surfaces as the OIDC preferred_username claim so the customer BFF maps the
// session onto the customer record.
type CreateHumanUserParams struct {
	UserID      string
	Username    string
	Email       string
	DisplayName string
	GivenName   string
	FamilyName  string
	Password    string
}

// CreateHumanUserResult is the parsed success response of a user creation.
type CreateHumanUserResult struct {
	UserID string
}

// Config holds configuration parameters for the client.
type Config struct {
	// BaseURL is the ZITADEL instance root, e.g.
	// http://zitadel-service.oci-core.svc.cluster.local:8080 or
	// https://auth.oci.local.
	BaseURL string
	// OrganizationID targets the organization in which users are created
	// (sent as organization.orgId in the request body).
	OrganizationID string
	// InstanceDomain, when set, overrides the HTTP Host header. ZITADEL
	// routes instances by domain; when the client dials a cluster-internal
	// FQDN that differs from the instance's registered domain the Host
	// header must carry the registered domain.
	InstanceDomain string
	// Token is a service-account personal access token (Bearer).
	Token string
	// HTTPClient overrides the default client.
	HTTPClient *http.Client
}

// NewClient creates a new ZITADEL management client.
func NewClient(cfg Config) *Client {
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &Client{
		baseURL:        strings.TrimRight(cfg.BaseURL, "/"),
		organizationID: strings.TrimSpace(cfg.OrganizationID),
		instanceDomain: strings.TrimSpace(cfg.InstanceDomain),
		token:          strings.TrimSpace(cfg.Token),
		httpClient:     httpClient,
	}
}

// NewFromEnv builds a client from the standard environment variables, or
// returns nil when any required variable is missing (unconfigured: callers
// keep session-only onboarding instead of failing).
func NewFromEnv() *Client {
	baseURL := strings.TrimSpace(os.Getenv(EnvManagementBaseURL))
	orgID := strings.TrimSpace(os.Getenv(EnvOrganizationID))
	token := strings.TrimSpace(os.Getenv(EnvManagementToken))
	if baseURL == "" || orgID == "" || token == "" {
		return nil
	}
	return NewClient(Config{
		BaseURL:        baseURL,
		OrganizationID: orgID,
		InstanceDomain: os.Getenv(EnvInstanceDomain),
		Token:          token,
	})
}

type addHumanUserRequest struct {
	UserID       string          `json:"userId,omitempty"`
	Username     string          `json:"username"`
	Organization *organizationRef `json:"organization,omitempty"`
	Profile      *humanProfile   `json:"profile"`
	Email        *humanEmail     `json:"email"`
	Password     *passwordPayload `json:"password,omitempty"`
}

type organizationRef struct {
	OrgID string `json:"orgId"`
}

type humanProfile struct {
	GivenName    string `json:"givenName"`
	FamilyName   string `json:"familyName"`
	DisplayName  string `json:"displayName,omitempty"`
}

type humanEmail struct {
	Email      string `json:"email"`
	IsVerified bool   `json:"isVerified"`
}

type passwordPayload struct {
	Password       string `json:"password"`
	ChangeRequired bool   `json:"changeRequired"`
}

type addHumanUserResponse struct {
	UserID string `json:"userId"`
}

type statusErrorBody struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// CreateHumanUser creates a HUMAN user in the configured organization
// (POST /v2beta/users/human). The email is marked verified and the supplied
// password is set inline, so the investor can immediately authenticate
// through the OIDC flow without a verification or password-reset round trip.
func (c *Client) CreateHumanUser(ctx context.Context, params CreateHumanUserParams) (*CreateHumanUserResult, error) {
	if c == nil {
		return nil, fmt.Errorf("zitadel client is not configured")
	}
	body := addHumanUserRequest{
		Username:     strings.TrimSpace(params.Username),
		UserID:       strings.TrimSpace(params.UserID),
		Organization: &organizationRef{OrgID: c.organizationID},
		Profile: &humanProfile{
			GivenName:   strings.TrimSpace(params.GivenName),
			FamilyName:  strings.TrimSpace(params.FamilyName),
			DisplayName: strings.TrimSpace(params.DisplayName),
		},
		Email: &humanEmail{
			Email:      strings.TrimSpace(params.Email),
			IsVerified: true,
		},
		Password: &passwordPayload{
			Password: params.Password,
		},
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal create user request: %w", err)
	}

	endpoint := c.baseURL + "/v2beta/users/human"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("build create user request: %w", err)
	}
	if c.instanceDomain != "" {
		req.Host = c.instanceDomain
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("zitadel user creation request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	// AddHumanUser is served through the gRPC-gateway HTTP binding, which
	// answers a successful create with 200 OK (201 is tolerated for
	// compatibility with gateway variants that use Created).
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		var statusBody statusErrorBody
		_ = json.NewDecoder(resp.Body).Decode(&statusBody)
		return nil, &APIError{
			StatusCode: resp.StatusCode,
			Code:       statusBody.Code,
			Message:    statusBody.Message,
		}
	}

	var created addHumanUserResponse
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		return nil, fmt.Errorf("decode create user response: %w", err)
	}
	if created.UserID == "" {
		return nil, fmt.Errorf("zitadel returned an empty user id")
	}
	return &CreateHumanUserResult{UserID: created.UserID}, nil
}

// SplitDisplayName splits a full legal name into given/family parts, both
// non-empty (ZITADEL requires both fields on the human profile). A single
// token is used for both parts.
func SplitDisplayName(fullName string) (given, family string) {
	fields := strings.Fields(fullName)
	if len(fields) == 0 {
		return "", ""
	}
	if len(fields) == 1 {
		return fields[0], fields[0]
	}
	return fields[0], strings.Join(fields[1:], " ")
}
