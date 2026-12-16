package snipeit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Client interacts with the Snipe-IT IT Asset Management REST API.
type Client struct {
	baseURL        string
	apiKey         string
	defaultAssetID int64
	httpClient     *http.Client

	statusMu         sync.Mutex
	resolvedStatusID int64
}

// Config provides configuration for the Snipe-IT client.
type Config struct {
	BaseURL    string
	APIKey     string
	// DefaultAssetID is the deploy-pool laptop asset checked out during
	// onboarding. It is resolved dynamically at provisioning time (see
	// scripts/bootstrap-cots-tokens.sh) so core apps never hardcode asset IDs.
	DefaultAssetID int64
	HTTPClient     *http.Client
}

// apiEnvelope captures the Snipe-IT standard API response wrapper
// ({"status":..., "messages":..., "payload":...}). Snipe-IT answers many
// failures (validation errors, unknown assets) with HTTP 200 and an
// "error" status inside the body, so every write must inspect the envelope
// instead of trusting the HTTP status code alone.
type apiEnvelope struct {
	Status   json.RawMessage `json:"status"`
	Messages json.RawMessage `json:"messages"`
}

// statusString returns the envelope status, or "" when the body carries no
// string status (e.g. single-asset reads serialize "status" as an object).
func (e apiEnvelope) statusString() string {
	var s string
	if len(e.Status) == 0 || json.Unmarshal(e.Status, &s) != nil {
		return ""
	}
	return s
}

// errorText renders the envelope messages for error reporting.
func (e apiEnvelope) errorText() string {
	trimmed := strings.TrimSpace(string(e.Messages))
	if trimmed == "" || trimmed == "null" {
		return "unknown Snipe-IT API error"
	}
	return trimmed
}

// checkEnvelope returns a non-nil error when the body carries a standard
// API envelope with one of the given failure statuses.
func checkEnvelope(bodyBytes []byte, failureStatuses ...string) error {
	var env apiEnvelope
	if json.Unmarshal(bodyBytes, &env) != nil {
		return nil
	}
	status := env.statusString()
	if slices.Contains(failureStatuses, status) && status != "" {
		return errors.New(env.errorText())
	}
	return nil
}

// Timestamp decodes both the plain RFC 3339 string and the
// {"datetime","formatted"} object embedded in asset list rows by the
// in-cluster Snipe-IT build.
type Timestamp struct {
	Time time.Time
}

func (t *Timestamp) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if trimmed[0] == '"' {
		return json.Unmarshal([]byte(trimmed), &t.Time)
	}
	var obj struct {
		Datetime string `json:"datetime"`
	}
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return err
	}
	if obj.Datetime == "" {
		return nil
	}
	parsed, err := time.Parse("2006-01-02 15:04:05", obj.Datetime)
	if err != nil {
		return err
	}
	t.Time = parsed
	return nil
}

// AssetAssignment identifies the current owner of an asset. Live Snipe-IT
// serializes assigned_to as a nested user object (or null); legacy and
// fixture responses may embed a plain owner-ID string, so decoding accepts
// both shapes.
type AssetAssignment struct {
	ID       int64  `json:"id"`
	Username string `json:"username,omitempty"`
	Name     string `json:"name,omitempty"`
	// Type is "user" in most responses; the in-cluster Snipe-IT build
	// persists the FQCN "App\Models\User" in the owner-type column.
	Type string `json:"type,omitempty"`
	// LegacyID is set when the response embeds a plain string instead of
	// an object (the owner ID).
	LegacyID string `json:"-"`
}

func (a *AssetAssignment) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if trimmed[0] == '"' {
		return json.Unmarshal([]byte(trimmed), &a.LegacyID)
	}
	var obj struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
		Name     string `json:"name"`
		Type     string `json:"type"`
	}
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return err
	}
	a.ID, a.Username, a.Name, a.Type = obj.ID, obj.Username, obj.Name, obj.Type
	return nil
}

// OwnerID returns the numeric owner ID from either response shape.
func (a AssetAssignment) OwnerID() int64 {
	if a.ID != 0 {
		return a.ID
	}
	if id, err := strconv.ParseInt(a.LegacyID, 10, 64); err == nil {
		return id
	}
	return 0
}

// StatusLabelRef is the status label embedded in asset responses. List rows
// and the single-asset view serialize it as a nested object while some
// responses use a plain name string, so decoding accepts both shapes.
type StatusLabelRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func (s *StatusLabelRef) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if trimmed[0] == '"' {
		var name string
		if err := json.Unmarshal([]byte(trimmed), &name); err != nil {
			return err
		}
		s.Name = name
		return nil
	}
	var tmp struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(trimmed), &tmp); err != nil {
		return err
	}
	s.ID, s.Name = tmp.ID, tmp.Name
	return nil
}

// Asset represents a physical hardware asset tracked in Snipe-IT.
type Asset struct {
	ID          int64           `json:"id"`
	AssetTag    string          `json:"asset_tag"`
	Name        string          `json:"name"`
	Model       AssetModel      `json:"model"`
	Serial      string          `json:"serial,omitempty"`
	StatusLabel StatusLabelRef  `json:"status_label,omitempty"`
	AssignedTo  AssetAssignment `json:"assigned_to,omitempty"`
	Notes       string          `json:"notes,omitempty"`
	CreatedAt   Timestamp       `json:"created_at,omitempty"`
}

// AssetModel is the hardware model embedded in Snipe-IT asset responses.
// Most Snipe-IT endpoints serialize the model as a nested object, while a
// few legacy responses use a plain string, so decoding accepts both shapes.
type AssetModel struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// UnmarshalJSON accepts both the nested-object and legacy plain-string forms.
func (m *AssetModel) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if trimmed[0] == '"' {
		var name string
		if err := json.Unmarshal([]byte(trimmed), &name); err != nil {
			return err
		}
		m.Name = name
		return nil
	}
	var obj struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return err
	}
	m.ID = obj.ID
	m.Name = obj.Name
	return nil
}

// CheckoutRequest specifies parameters for checking out hardware to a Snipe-IT user.
type CheckoutRequest struct {
	AssetID        int64  `json:"asset_id"`
	AssignedUserID int64  `json:"assigned_user_id"`
	Note           string `json:"note,omitempty"`
}

// User represents a user account in Snipe-IT. EmployeeNum stores the
// workforce employee ID that the account is mapped to.
type User struct {
	ID          int64  `json:"id"`
	Username    string `json:"username"`
	FirstName   string `json:"first_name"`
	LastName    string `json:"last_name"`
	Email       string `json:"email"`
	EmployeeNum string `json:"employee_num"`
}

// UserSpec identifies a workforce employee for the Snipe-IT user mapping.
type UserSpec struct {
	EmployeeNum string
	Username    string
	FirstName   string
	LastName    string
	Email       string
	JobTitle    string
}

// AssetDetail is the single-asset response shape; Snipe-IT embeds the model
// as a nested object on detail endpoints.
type AssetDetail struct {
	ID       int64       `json:"id"`
	AssetTag string      `json:"asset_tag"`
	Name     string      `json:"name"`
	Model    *AssetModel `json:"model"`
}

// NewAssetRequest specifies a hardware asset to register in Snipe-IT.
type NewAssetRequest struct {
	Name     string
	AssetTag string
	ModelID  int64
	// StatusID is the Snipe-IT status label for the new asset. When zero,
	// the client resolves the OCI deploy-pool default ("Ready to Deploy")
	// from the live status-label list.
	StatusID       int64
	AssignedUser   int64 // 0 = no checkout; otherwise the Snipe-IT user ID
	CheckoutToUser bool
	Note           string
}

// CheckinRequest specifies parameters for checking in / returning hardware.
type CheckinRequest struct {
	AssetID int64  `json:"asset_id"`
	Note    string `json:"note,omitempty"`
}

// AssetRecoveryTicket represents an equipment recovery workflow for departing employees.
type AssetRecoveryTicket struct {
	TicketID     string    `json:"ticket_id"`
	EmployeeID   string    `json:"employee_id"`
	Assets       []Asset   `json:"assets"`
	Status       string    `json:"status"` // "Pending Recovery", "Completed"
	Reason       string    `json:"reason"`
	CreatedAt    time.Time `json:"created_at"`
}

// DefaultAssetID returns the deploy-pool laptop asset ID configured for
// onboarding checkouts (0 when none is configured).
func (c *Client) DefaultAssetID() int64 {
	return c.defaultAssetID
}

// NewClient initializes a new Snipe-IT client.
func NewClient(cfg Config) *Client {
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	return &Client{
		baseURL:        strings.TrimSuffix(cfg.BaseURL, "/"),
		apiKey:         cfg.APIKey,
		defaultAssetID: cfg.DefaultAssetID,
		httpClient:     hc,
	}
}

func (c *Client) newRequest(ctx context.Context, method, path string, body any) (*http.Request, error) {
	var bodyReader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("failed to encode Snipe-IT request body: %w", err)
		}
		bodyReader = bytes.NewReader(data)
	}

	url := fmt.Sprintf("%s%s", c.baseURL, path)
	req, err := http.NewRequestWithContext(ctx, method, url, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("failed to create Snipe-IT HTTP request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	return req, nil
}

// execute performs a Snipe-IT API round trip with bounded retry on HTTP
// 429. Snipe-IT throttles concurrent API callers (rate-limit middleware
// rejects the request before any handler runs, so replaying a 429 is safe
// for reads and writes alike); under concurrent onboarding/offboarding
// sagas the throttle fires routinely. The retry delay honors the
// Retry-After header when present, falls back to capped exponential
// backoff otherwise, and stays small enough to fit inside the caller's
// request budget (the sagas run synchronously under an ~10s HTTP/gRPC
// deadline), so a throttled call converges instead of failing the saga
// fail-closed.
func (c *Client) execute(ctx context.Context, method, path string, body any) (*http.Response, []byte, error) {
	const (
		maxAttempts    = 4
		baseRetryDelay = 250 * time.Millisecond
		maxRetryDelay  = 2500 * time.Millisecond
	)
	for attempt := 1; ; attempt++ {
		httpReq, err := c.newRequest(ctx, method, path, body)
		if err != nil {
			return nil, nil, err
		}
		resp, err := c.httpClient.Do(httpReq)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to execute Snipe-IT %s %s request: %w", method, path, err)
		}
		respBytes, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return nil, nil, fmt.Errorf("failed to read Snipe-IT %s %s response: %w", method, path, readErr)
		}
		if resp.StatusCode != http.StatusTooManyRequests || attempt == maxAttempts {
			return resp, respBytes, nil
		}
		delay := parseRetryAfter(resp.Header.Get("Retry-After"))
		if delay <= 0 {
			delay = baseRetryDelay << (attempt - 1)
		}
		if delay > maxRetryDelay {
			delay = maxRetryDelay
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(delay):
		}
	}
}

// parseRetryAfter decodes the Retry-After header as either delta-seconds
// or an HTTP date, returning 0 when the header is absent or unusable.
func parseRetryAfter(value string) time.Duration {
	if value == "" {
		return 0
	}
	if secs, err := strconv.Atoi(value); err == nil && secs >= 0 {
		return time.Duration(secs) * time.Second
	}
	if when, err := http.ParseTime(value); err == nil {
		if d := time.Until(when); d > 0 {
			return d
		}
	}
	return 0
}

// CheckoutAsset checks out an IT asset to a Snipe-IT user.
func (c *Client) CheckoutAsset(ctx context.Context, req CheckoutRequest) (*Asset, error) {
	if req.AssetID == 0 || req.AssignedUserID == 0 {
		return nil, errors.New("asset_id and assigned_user_id are required for checkout")
	}

	path := fmt.Sprintf("/api/v1/hardware/%d/checkout", req.AssetID)
	payload := map[string]any{
		"assigned_user":    req.AssignedUserID,
		"checkout_to_type": "user",
		"note":             req.Note,
	}

	resp, bodyBytes, err := c.execute(ctx, http.MethodPost, path, payload)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("snipe-it CheckoutAsset returned status %d: %s", resp.StatusCode, string(bodyBytes))
	}
	if err := checkEnvelope(bodyBytes, "error"); err != nil {
		return nil, fmt.Errorf("snipe-it CheckoutAsset rejected: %w", err)
	}

	return &Asset{
		ID:          req.AssetID,
		AssignedTo:  AssetAssignment{ID: req.AssignedUserID, Type: "user"},
		StatusLabel: StatusLabelRef{Name: "Deployed"},
		Notes:       req.Note,
	}, nil
}

// CheckinAsset checks in an IT asset from an employee during offboarding.
func (c *Client) CheckinAsset(ctx context.Context, assetID int64, req CheckinRequest) (*Asset, error) {
	if assetID == 0 {
		return nil, errors.New("asset_id is required for checkin")
	}

	path := fmt.Sprintf("/api/v1/hardware/%d/checkin", assetID)
	payload := map[string]any{
		"note": req.Note,
	}

	resp, bodyBytes, err := c.execute(ctx, http.MethodPost, path, payload)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("snipe-it CheckinAsset returned status %d: %s", resp.StatusCode, string(bodyBytes))
	}
	// "already_checked_in" and "updated_without_checkin" are acceptable
	// recovery outcomes; only hard failures must surface.
	if err := checkEnvelope(bodyBytes, "error", "save_failed"); err != nil {
		return nil, fmt.Errorf("snipe-it CheckinAsset rejected: %w", err)
	}

	return &Asset{
		ID:          assetID,
		StatusLabel: StatusLabelRef{Name: "Ready to Deploy"},
		Notes:       req.Note,
	}, nil
}

// FindUserByEmployeeNum returns the Snipe-IT user mapped to the given
// workforce employee ID, or nil when no mapping exists yet.
func (c *Client) FindUserByEmployeeNum(ctx context.Context, employeeNum string) (*User, error) {
	if employeeNum == "" {
		return nil, errors.New("employee_num cannot be empty")
	}

	path := "/api/v1/users?employee_num=" + url.QueryEscape(employeeNum)
	resp, bodyBytes, err := c.execute(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("snipe-it FindUserByEmployeeNum returned status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var res struct {
		Rows []User `json:"rows"`
	}
	if err := json.Unmarshal(bodyBytes, &res); err != nil {
		return nil, fmt.Errorf("failed to decode Snipe-IT users response: %w", err)
	}
	if len(res.Rows) == 0 {
		return nil, nil
	}
	return &res.Rows[0], nil
}

// EnsureUser finds or creates the Snipe-IT user mapped to spec.EmployeeNum.
func (c *Client) EnsureUser(ctx context.Context, spec UserSpec) (*User, error) {
	if spec.EmployeeNum == "" {
		return nil, errors.New("employee_num is required to ensure a Snipe-IT user")
	}
	if found, err := c.FindUserByEmployeeNum(ctx, spec.EmployeeNum); err != nil {
		return nil, err
	} else if found != nil {
		return found, nil
	}

	payload := map[string]any{
		"username":     spec.Username,
		"first_name":   spec.FirstName,
		"last_name":    spec.LastName,
		"email":        spec.Email,
		"employee_num": spec.EmployeeNum,
	}
	if spec.JobTitle != "" {
		payload["jobtitle"] = spec.JobTitle
	}

	resp, bodyBytes, err := c.execute(ctx, http.MethodPost, "/api/v1/users", payload)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("snipe-it EnsureUser returned status %d: %s", resp.StatusCode, string(bodyBytes))
	}
	// Duplicate usernames and validation failures answer HTTP 200 with a
	// standard "error" envelope.
	if err := checkEnvelope(bodyBytes, "error"); err != nil {
		return nil, fmt.Errorf("snipe-it EnsureUser rejected: %w", err)
	}

	var res struct {
		Payload User `json:"payload"`
	}
	if err := json.Unmarshal(bodyBytes, &res); err != nil {
		return nil, fmt.Errorf("failed to decode Snipe-IT user creation response: %w", err)
	}
	if res.Payload.ID == 0 {
		return nil, errors.New("snipe-it EnsureUser returned a user without an ID")
	}
	return &res.Payload, nil
}

// GetAsset fetches a single hardware asset by ID (detail shape, including
// the nested model).
func (c *Client) GetAsset(ctx context.Context, assetID int64) (*AssetDetail, error) {
	if assetID == 0 {
		return nil, errors.New("asset_id is required")
	}

	path := fmt.Sprintf("/api/v1/hardware/%d", assetID)
	resp, bodyBytes, err := c.execute(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("snipe-it GetAsset returned status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	// Single-asset reads serialize the asset at the top level (no "payload"
	// wrapper); unknown or unauthorized assets answer HTTP 200 with a
	// standard error envelope, which decodes into a zero-value detail.
	var detail AssetDetail
	if err := json.Unmarshal(bodyBytes, &detail); err != nil {
		return nil, fmt.Errorf("failed to decode Snipe-IT asset response: %w", err)
	}
	if detail.ID == 0 {
		var env apiEnvelope
		if json.Unmarshal(bodyBytes, &env) == nil && env.statusString() != "" {
			return nil, fmt.Errorf("snipe-it GetAsset rejected for asset %d: %s", assetID, env.errorText())
		}
		return nil, fmt.Errorf("snipe-it asset %d not found or not visible", assetID)
	}
	return &detail, nil
}

// CreateAsset registers a new hardware asset in Snipe-IT, optionally
// checking it out to a user in the same request.
func (c *Client) CreateAsset(ctx context.Context, req NewAssetRequest) (*Asset, error) {
	if req.Name == "" || req.ModelID == 0 {
		return nil, errors.New("name and model_id are required to create a Snipe-IT asset")
	}

	statusID := req.StatusID
	if statusID == 0 {
		resolved, resolveErr := c.resolveDefaultStatusID(ctx)
		if resolveErr != nil {
			return nil, fmt.Errorf("snipe-it status label resolution failed: %w", resolveErr)
		}
		statusID = resolved
	}

	payload := map[string]any{
		"name":      req.Name,
		"asset_tag": req.AssetTag,
		"model_id":  req.ModelID,
		"status_id": statusID,
	}
	if req.CheckoutToUser && req.AssignedUser != 0 {
		payload["assigned_user"] = req.AssignedUser
		payload["checkout_to_type"] = "user"
	}
	if req.Note != "" {
		payload["note"] = req.Note
	}

	resp, bodyBytes, err := c.execute(ctx, http.MethodPost, "/api/v1/hardware", payload)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("snipe-it CreateAsset returned status %d: %s", resp.StatusCode, string(bodyBytes))
	}
	// Validation failures answer HTTP 200 with a standard "error" envelope.
	if err := checkEnvelope(bodyBytes, "error"); err != nil {
		return nil, fmt.Errorf("snipe-it CreateAsset rejected: %w", err)
	}

	var res struct {
		Payload struct {
			ID       int64  `json:"id"`
			AssetTag string `json:"asset_tag"`
			Name     string `json:"name"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(bodyBytes, &res); err != nil {
		return nil, fmt.Errorf("failed to decode Snipe-IT asset creation response: %w", err)
	}
	if res.Payload.ID == 0 {
		return nil, errors.New("snipe-it CreateAsset response carried no asset id")
	}
	return &Asset{ID: res.Payload.ID, AssetTag: res.Payload.AssetTag, Name: res.Payload.Name}, nil
}

// resolveDefaultStatusID returns the status label id used for newly
// provisioned deploy-pool hardware. Snipe-IT requires status_id on asset
// creation; the OCI deploy flow standardizes on the "Ready to Deploy"
// label and falls back to the first unarchived label when that name is
// absent. The resolution is cached per client.
func (c *Client) resolveDefaultStatusID(ctx context.Context) (int64, error) {
	c.statusMu.Lock()
	cached := c.resolvedStatusID
	c.statusMu.Unlock()
	if cached != 0 {
		return cached, nil
	}

	resp, bodyBytes, err := c.execute(ctx, http.MethodGet, "/api/v1/statuslabels?limit=100", nil)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("snipe-it status label lookup returned status %d: %s", resp.StatusCode, string(bodyBytes))
	}
	if err := checkEnvelope(bodyBytes, "error"); err != nil {
		return 0, fmt.Errorf("snipe-it status label lookup rejected: %w", err)
	}

	var res struct {
		Rows []struct {
			ID       int64  `json:"id"`
			Name     string `json:"name"`
			Archived bool   `json:"archived"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(bodyBytes, &res); err != nil {
		return 0, fmt.Errorf("failed to decode Snipe-IT status label response: %w", err)
	}

	var resolved int64
	for _, row := range res.Rows {
		if strings.EqualFold(strings.TrimSpace(row.Name), "Ready to Deploy") {
			resolved = row.ID
			break
		}
		if resolved == 0 && !row.Archived {
			resolved = row.ID
		}
	}
	if resolved == 0 {
		return 0, errors.New("snipe-it exposes no usable status label for asset creation")
	}

	c.statusMu.Lock()
	c.resolvedStatusID = resolved
	c.statusMu.Unlock()
	return resolved, nil
}

// ListAssignedAssetsByUser returns all hardware assets currently checked out
// to a Snipe-IT user. The query passes the FQCN owner type the in-cluster
// Snipe-IT build persists ("App\Models\User"), and rows are additionally
// filtered client-side because some builds ignore list filters entirely.
func (c *Client) ListAssignedAssetsByUser(ctx context.Context, userID int64) ([]Asset, error) {
	if userID == 0 {
		return nil, errors.New("user id cannot be empty")
	}

	path := fmt.Sprintf("/api/v1/hardware?assigned_to=%d&assigned_type=%s&limit=%d",
		userID, url.QueryEscape("App\\Models\\User"), 100)
	resp, bodyBytes, err := c.execute(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("snipe-it ListAssignedAssetsByUser returned status %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var res struct {
		Rows []Asset `json:"rows"`
	}
	if err := json.Unmarshal(bodyBytes, &res); err != nil {
		return nil, fmt.Errorf("failed to decode assets list response: %w", err)
	}

	assigned := make([]Asset, 0, len(res.Rows))
	for _, row := range res.Rows {
		if row.AssignedTo.OwnerID() == userID &&
			(row.AssignedTo.Type == "" || strings.Contains(strings.ToLower(row.AssignedTo.Type), "user")) {
			assigned = append(assigned, row)
		}
	}
	return assigned, nil
}

// FindAssetByTag looks up a hardware asset by its exact asset tag. Some
// Snipe-IT builds ignore list filters, so rows are matched client-side as
// well. It returns (nil, nil) when no asset carries the tag.
func (c *Client) FindAssetByTag(ctx context.Context, assetTag string) (*Asset, error) {
	if assetTag == "" {
		return nil, errors.New("asset_tag cannot be empty")
	}

	path := fmt.Sprintf("/api/v1/hardware?asset_tag=%s&limit=%d", url.QueryEscape(assetTag), 100)
	resp, bodyBytes, err := c.execute(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("snipe-it FindAssetByTag returned status %d: %s", resp.StatusCode, string(bodyBytes))
	}
	if err := checkEnvelope(bodyBytes, "error"); err != nil {
		return nil, fmt.Errorf("snipe-it FindAssetByTag rejected: %w", err)
	}

	var res struct {
		Rows []Asset `json:"rows"`
	}
	if err := json.Unmarshal(bodyBytes, &res); err != nil {
		return nil, fmt.Errorf("failed to decode assets list response: %w", err)
	}

	for i := range res.Rows {
		if res.Rows[i].AssetTag == assetTag {
			return &res.Rows[i], nil
		}
	}
	return nil, nil
}

// CreateAssetRecoveryTicket resolves the Snipe-IT user mapped to the
// workforce employee, checks in every asset currently assigned to that user
// (the live offboarding mutation), and returns a recovery summary.
func (c *Client) CreateAssetRecoveryTicket(ctx context.Context, employeeID, reason string) (*AssetRecoveryTicket, error) {
	if employeeID == "" {
		return nil, errors.New("employee_id cannot be empty")
	}

	user, err := c.FindUserByEmployeeNum(ctx, employeeID)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve Snipe-IT user for recovery: %w", err)
	}
	var assets []Asset
	if user != nil {
		assets, err = c.ListAssignedAssetsByUser(ctx, user.ID)
		if err != nil {
			return nil, fmt.Errorf("failed to list assigned assets for recovery: %w", err)
		}
		for i := range assets {
			if _, err := c.CheckinAsset(ctx, assets[i].ID, CheckinRequest{Note: fmt.Sprintf("Offboarding recovery: %s", reason)}); err != nil {
				return nil, fmt.Errorf("failed to check in asset %s during recovery: %w", assets[i].AssetTag, err)
			}
			assets[i].StatusLabel = StatusLabelRef{Name: "Ready to Deploy"}
		}
	}
	ticketID := fmt.Sprintf("RECOVER-%s-%d", employeeID, time.Now().Unix())

	ticket := &AssetRecoveryTicket{
		TicketID:   ticketID,
		EmployeeID: employeeID,
		Assets:     assets,
		Status:     "Pending Recovery",
		Reason:     reason,
		CreatedAt:  time.Now().UTC(),
	}

	return ticket, nil
}
