package frappe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client handles REST communication with Frappe HR / ERPNext.
type Client struct {
	baseURL    string
	siteName   string
	apiKey     string
	apiSecret  string
	httpClient *http.Client
}

// APIError represents a non-2xx response from the Frappe/ERPNext REST API.
// The upstream body is retained for server-side logging only and must never
// be surfaced to portal clients.
type APIError struct {
	StatusCode int
	Body       string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("frappe api error (status %d): %s", e.StatusCode, e.Body)
}

// DefaultCompany is the ERPNext Company document the payroll integration
// targets when none is supplied.
const DefaultCompany = "Orange Cat Investments LLC"

// Config holds configuration parameters for the Frappe HR client.
type Config struct {
	BaseURL string
	// SiteName is the Frappe site (e.g. erpnext.oci.local) targeted on
	// multi-site hosts. It is sent as the X-Frappe-Site-Name header so
	// in-cluster service-URL requests resolve to the correct site.
	SiteName   string
	APIKey     string
	APISecret  string
	HTTPClient *http.Client
}

// Timesheet represents a Frappe HR Timesheet DocType.
type Timesheet struct {
	Name              string     `json:"name,omitempty"`
	TimesheetID       string     `json:"timesheet_id,omitempty"`
	Employee          string     `json:"employee,omitempty"`
	EmployeeID        string     `json:"employee_id,omitempty"`
	StartDate         string     `json:"start_date,omitempty"`
	ShiftDate         string     `json:"shift_date,omitempty"`
	EndDate           string     `json:"end_date,omitempty"`
	StartTime         *time.Time `json:"start_time,omitempty"`
	EndTime           *time.Time `json:"end_time,omitempty"`
	BreakMinutes      int        `json:"break_minutes,omitempty"`
	TotalHours        float64    `json:"total_hours,omitempty"`
	HoursWorked       float64    `json:"hours_worked,omitempty"`
	Billable          bool       `json:"billable,omitempty"`
	Status            string     `json:"status"` // "Draft", "Submitted", "Approved", "Cancelled", "submitted", "approved", "rejected"
	TimeLogs          []TimeLog  `json:"time_logs,omitempty"`
	TaskCode          string     `json:"task_code,omitempty"`
	CostCenter        string     `json:"cost_center,omitempty"`
	Notes             *string    `json:"notes,omitempty"`
	ApprovedBy        *string    `json:"approved_by,omitempty"`
	ApprovedAt        *time.Time `json:"approved_at,omitempty"`
	FrappeTimesheetID *string    `json:"frappe_timesheet_id,omitempty"`
	CreatedAt         time.Time  `json:"created_at,omitempty"`
	UpdatedAt         time.Time  `json:"updated_at,omitempty"`
}

// Normalize ensures canonical mapping between Frappe HR DocType attributes and domain fields.
func (t *Timesheet) Normalize() {
	if t.TimesheetID == "" && t.Name != "" {
		t.TimesheetID = t.Name
	}
	if t.Name == "" && t.TimesheetID != "" {
		t.Name = t.TimesheetID
	}
	if t.EmployeeID == "" && t.Employee != "" {
		t.EmployeeID = t.Employee
	}
	if t.Employee == "" && t.EmployeeID != "" {
		t.Employee = t.EmployeeID
	}
	if t.ShiftDate == "" && t.StartDate != "" {
		t.ShiftDate = t.StartDate
	}
	if t.StartDate == "" && t.ShiftDate != "" {
		t.StartDate = t.ShiftDate
	}
	if t.EndDate == "" && t.ShiftDate != "" {
		t.EndDate = t.ShiftDate
	}
	if t.HoursWorked == 0 && t.TotalHours != 0 {
		t.HoursWorked = t.TotalHours
	}
	if t.TotalHours == 0 && t.HoursWorked != 0 {
		t.TotalHours = t.HoursWorked
	}
	if t.FrappeTimesheetID == nil && t.Name != "" {
		name := t.Name
		t.FrappeTimesheetID = &name
	}
	if t.TaskCode == "" && len(t.TimeLogs) > 0 {
		t.TaskCode = t.TimeLogs[0].ActivityType
	}
	if t.CostCenter == "" && len(t.TimeLogs) > 0 {
		t.CostCenter = t.TimeLogs[0].CostCenter
	}
	if !t.Billable && len(t.TimeLogs) > 0 && t.TimeLogs[0].Billable == 1 {
		t.Billable = true
	}
	if t.StartTime == nil && len(t.TimeLogs) > 0 && t.TimeLogs[0].FromTime != "" {
		if pt, err := time.Parse("2006-01-02 15:04:05", t.TimeLogs[0].FromTime); err == nil {
			t.StartTime = &pt
		} else if pt, err := time.Parse(time.RFC3339, t.TimeLogs[0].FromTime); err == nil {
			t.StartTime = &pt
		}
	}
	if t.EndTime == nil && len(t.TimeLogs) > 0 && t.TimeLogs[0].ToTime != "" {
		if pt, err := time.Parse("2006-01-02 15:04:05", t.TimeLogs[0].ToTime); err == nil {
			t.EndTime = &pt
		} else if pt, err := time.Parse(time.RFC3339, t.TimeLogs[0].ToTime); err == nil {
			t.EndTime = &pt
		}
	}
	if len(t.TimeLogs) == 0 && t.StartTime != nil && t.EndTime != nil {
		billableInt := 0
		if t.Billable {
			billableInt = 1
		}
		t.TimeLogs = []TimeLog{
			{
				ActivityType: t.TaskCode,
				FromTime:     t.StartTime.Format("2006-01-02 15:04:05"),
				ToTime:       t.EndTime.Format("2006-01-02 15:04:05"),
				Hours:        t.HoursWorked,
				Billable:     billableInt,
				CostCenter:   t.CostCenter,
			},
		}
	}
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now().UTC()
	}
	if t.UpdatedAt.IsZero() {
		t.UpdatedAt = time.Now().UTC()
	}
}

// TimeLog represents a row in Frappe HR Timesheet Detail table.
type TimeLog struct {
	ActivityType string  `json:"activity_type"`
	FromTime     string  `json:"from_time"`
	ToTime       string  `json:"to_time"`
	Hours        float64 `json:"hours"`
	Billable     int     `json:"billable"` // 1 or 0
	CostCenter   string  `json:"cost_center,omitempty"`
}

// SalaryComponent represents an itemized earning or deduction row on a Salary Slip.
type SalaryComponent struct {
	SalaryComponent string  `json:"salary_component"`
	Type            string  `json:"type"` // "Earning" or "Deduction"
	Amount          float64 `json:"amount"`
	Description     string  `json:"description,omitempty"`
}

// SalarySlip represents a Frappe HR Salary Slip DocType.
type SalarySlip struct {
	Name            string            `json:"name,omitempty"`
	SalarySlipID    string            `json:"salary_slip_id,omitempty"`
	Employee        string            `json:"employee"`
	EmployeeID      string            `json:"employee_id,omitempty"`
	EmployeeName    string            `json:"employee_name"`
	PostingDate     string            `json:"posting_date"`
	StartDate       string            `json:"start_date"`
	EndDate         string            `json:"end_date"`
	GrossPay        float64           `json:"gross_pay"`
	TotalDeductions float64           `json:"total_deductions"`
	NetPay          float64           `json:"net_pay"`
	Currency        string            `json:"currency,omitempty"`
	Status          string            `json:"status"` // "Draft", "Submitted", "Cancelled"
	Earnings        []SalaryComponent `json:"earnings,omitempty"`
	Deductions      []SalaryComponent `json:"deductions,omitempty"`
	PayrollEntry    *string           `json:"payroll_entry,omitempty"`
}

// Normalize ensures canonical mapping between Frappe HR DocType attributes and domain fields.
func (s *SalarySlip) Normalize() {
	if s.SalarySlipID == "" && s.Name != "" {
		s.SalarySlipID = s.Name
	}
	if s.Name == "" && s.SalarySlipID != "" {
		s.Name = s.SalarySlipID
	}
	if s.EmployeeID == "" && s.Employee != "" {
		s.EmployeeID = s.Employee
	}
	if s.Employee == "" && s.EmployeeID != "" {
		s.Employee = s.EmployeeID
	}
	if s.Currency == "" {
		s.Currency = "USD"
	}
}

// PayrollEntry represents a Frappe HR Payroll Entry DocType for executing bulk payroll runs.
type PayrollEntry struct {
	Name                 string   `json:"name,omitempty"`
	PayrollEntryID       string   `json:"payroll_entry_id,omitempty"`
	PostingDate          string   `json:"posting_date"`
	Company              string   `json:"company,omitempty"`
	Currency             string   `json:"currency,omitempty"`
	PayrollFrequency     string   `json:"payroll_frequency,omitempty"` // "Monthly", "Weekly", "Biweekly"
	StartDate            string   `json:"start_date"`
	EndDate              string   `json:"end_date"`
	Department           string   `json:"department,omitempty"`
	Status               string   `json:"status,omitempty"` // "Draft", "Submitted", "Cancelled" (computed server-side)
	SalarySlipsCreated   int      `json:"salary_slips_created,omitempty"`
	SalarySlipsSubmitted int      `json:"salary_slips_submitted,omitempty"`
	TotalGrossPay        float64  `json:"total_gross_pay,omitempty"`
	TotalNetPay          float64  `json:"total_net_pay,omitempty"`
	// Employees carries OCI employee IDs supplied by the caller; it is
	// input-only and never sent to Frappe as strings.
	Employees []string `json:"-"`
	// PayrollEmployeeDetails carries the "employees" child-table rows of
	// the Payroll Entry doctype; each row references a Frappe Employee
	// document name.
	PayrollEmployeeDetails []PayrollEmployeeDetail `json:"employees,omitempty"`
	// DisplayNames maps OCI employee IDs to display names for Frappe
	// Employee creation. Populated in-process by internal-bll only; it
	// never crosses the wire.
	DisplayNames map[string]string `json:"-"`
}

// PayrollEmployeeDetail is one row of the Payroll Entry child table.
type PayrollEmployeeDetail struct {
	Employee string `json:"employee"`
}

func (p *PayrollEntry) Normalize() {
	if p.PayrollEntryID == "" && p.Name != "" {
		p.PayrollEntryID = p.Name
	}
	if p.Name == "" && p.PayrollEntryID != "" {
		p.Name = p.PayrollEntryID
	}
	if p.Company == "" {
		p.Company = DefaultCompany
	}
	if p.Currency == "" {
		p.Currency = "USD"
	}
	if p.PayrollFrequency == "" {
		p.PayrollFrequency = "Monthly"
	}
	if p.PostingDate == "" {
		p.PostingDate = time.Now().UTC().Format("2006-01-02")
	}
	if p.Status == "" {
		p.Status = "Submitted"
	}
}

// Attendance represents a Frappe HR Attendance DocType.
type Attendance struct {
	Name           string `json:"name,omitempty"`
	Employee       string `json:"employee"`
	AttendanceDate string `json:"attendance_date"`
	Status         string `json:"status"` // "Present", "Absent", "Half Day", "On Leave"
	Shift          string `json:"shift,omitempty"`
	InTime         string `json:"in_time,omitempty"`
	OutTime        string `json:"out_time,omitempty"`
	LateEntry      int    `json:"late_entry,omitempty"`
	EarlyExit      int    `json:"early_exit,omitempty"`
}

// NewClient creates a new Frappe HR REST client.
func NewClient(cfg Config) *Client {
	baseURL := strings.TrimRight(cfg.BaseURL, "/")
	if baseURL == "" {
		baseURL = "http://frappe-hr-service.oci-internal.svc.cluster.local:8000"
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: 10 * time.Second,
		}
	}

	return &Client{
		baseURL:    baseURL,
		siteName:   cfg.SiteName,
		apiKey:     cfg.APIKey,
		apiSecret:  cfg.APISecret,
		httpClient: httpClient,
	}
}

func (c *Client) do(ctx context.Context, method, path string, body any, target any) error {
	fullURL := c.baseURL + path
	var bodyReader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request body: %w", err)
		}
		bodyReader = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, fullURL, bodyReader)
	if err != nil {
		return fmt.Errorf("create http request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if c.siteName != "" {
		req.Header.Set("X-Frappe-Site-Name", c.siteName)
	}
	if c.apiKey != "" && c.apiSecret != "" {
		req.Header.Set("Authorization", fmt.Sprintf("token %s:%s", c.apiKey, c.apiSecret))
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("execute request: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response body: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &APIError{StatusCode: resp.StatusCode, Body: string(respBytes)}
	}

	if target != nil {
		// Frappe wraps doc data in {"data": ...}
		wrapper := struct {
			Data json.RawMessage `json:"data"`
		}{}
		if err := json.Unmarshal(respBytes, &wrapper); err == nil && len(wrapper.Data) > 0 {
			if err := json.Unmarshal(wrapper.Data, target); err != nil {
				return json.Unmarshal(respBytes, target)
			}
			return nil
		}
		return json.Unmarshal(respBytes, target)
	}

	return nil
}

// CreateTimesheet creates a new Timesheet in Frappe HR.
func (c *Client) CreateTimesheet(ctx context.Context, ts *Timesheet) (*Timesheet, error) {
	var result Timesheet
	err := c.do(ctx, http.MethodPost, "/api/resource/Timesheet", ts, &result)
	if err != nil {
		return nil, err
	}
	result.Normalize()
	return &result, nil
}

// GetTimesheet retrieves a timesheet by ID/name.
func (c *Client) GetTimesheet(ctx context.Context, name string) (*Timesheet, error) {
	var result Timesheet
	err := c.do(ctx, http.MethodGet, "/api/resource/Timesheet/"+name, nil, &result)
	if err != nil {
		return nil, err
	}
	result.Normalize()
	return &result, nil
}

// ApproveTimesheet approves a timesheet by submitting it in Frappe
// (docstatus 1). The ERPNext Timesheet "status" field is read-only and
// computed server-side from the document workflow, so it must not be
// written explicitly.
func (c *Client) ApproveTimesheet(ctx context.Context, name string) (*Timesheet, error) {
	updatePayload := map[string]any{
		"docstatus": 1,
	}
	var result Timesheet
	err := c.do(ctx, http.MethodPut, "/api/resource/Timesheet/"+name, updatePayload, &result)
	if err != nil {
		return nil, err
	}
	result.Normalize()
	return &result, nil
}

// CancelTimesheet cancels a timesheet in Frappe (docstatus 2).
func (c *Client) CancelTimesheet(ctx context.Context, name string) (*Timesheet, error) {
	updatePayload := map[string]any{
		"docstatus": 2,
	}
	var result Timesheet
	err := c.do(ctx, http.MethodPut, "/api/resource/Timesheet/"+name, updatePayload, &result)
	if err != nil {
		return nil, err
	}
	result.Normalize()
	return &result, nil
}

// ListTimesheets retrieves timesheets from Frappe HR.
func (c *Client) ListTimesheets(ctx context.Context, employeeID, status string) ([]Timesheet, error) {
	path := "/api/resource/Timesheet?fields=[\"*\"]"
	if employeeID != "" && status != "" {
		path = fmt.Sprintf("/api/resource/Timesheet?fields=[\"*\"]&filters=[[\"employee\",\"=\",\"%s\"],[\"status\",\"=\",\"%s\"]]", employeeID, status)
	} else if employeeID != "" {
		path = fmt.Sprintf("/api/resource/Timesheet?fields=[\"*\"]&filters=[[\"employee\",\"=\",\"%s\"]]", employeeID)
	} else if status != "" {
		path = fmt.Sprintf("/api/resource/Timesheet?fields=[\"*\"]&filters=[[\"status\",\"=\",\"%s\"]]", status)
	}

	var list []Timesheet
	err := c.do(ctx, http.MethodGet, path, nil, &list)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Normalize()
	}
	return list, nil
}

// MarkAttendance logs daily attendance in Frappe HR.
func (c *Client) MarkAttendance(ctx context.Context, att *Attendance) (*Attendance, error) {
	var result Attendance
	err := c.do(ctx, http.MethodPost, "/api/resource/Attendance", att, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

// GetAttendance retrieves an attendance record by ID/name.
func (c *Client) GetAttendance(ctx context.Context, name string) (*Attendance, error) {
	var result Attendance
	err := c.do(ctx, http.MethodGet, "/api/resource/Attendance/"+name, nil, &result)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

// ListAttendance queries attendance records.
func (c *Client) ListAttendance(ctx context.Context, employeeID string) ([]Attendance, error) {
	path := "/api/resource/Attendance?fields=[\"*\"]"
	if employeeID != "" {
		path = fmt.Sprintf("/api/resource/Attendance?fields=[\"*\"]&filters=[[\"employee\",\"=\",\"%s\"]]", employeeID)
	}
	var list []Attendance
	err := c.do(ctx, http.MethodGet, path, nil, &list)
	if err != nil {
		return nil, err
	}
	return list, nil
}

// GetSalarySlips retrieves salary slips for an employee or all slips if employeeID is empty.
func (c *Client) GetSalarySlips(ctx context.Context, employeeID string) ([]SalarySlip, error) {
	path := "/api/resource/Salary Slip?fields=[\"*\"]"
	if employeeID != "" {
		path = fmt.Sprintf("/api/resource/Salary Slip?fields=[\"*\"]&filters=[[\"employee\",\"=\",\"%s\"]]", employeeID)
	}
	var slips []SalarySlip
	err := c.do(ctx, http.MethodGet, path, nil, &slips)
	if err != nil {
		return nil, err
	}
	for i := range slips {
		slips[i].Normalize()
	}
	return slips, nil
}

// GetSalarySlip retrieves a specific salary slip by name/ID.
func (c *Client) GetSalarySlip(ctx context.Context, name string) (*SalarySlip, error) {
	var slip SalarySlip
	err := c.do(ctx, http.MethodGet, "/api/resource/Salary Slip/"+name, nil, &slip)
	if err != nil {
		return nil, err
	}
	slip.Normalize()
	return &slip, nil
}

// CreateSalarySlip creates a single salary slip in Frappe HR.
func (c *Client) CreateSalarySlip(ctx context.Context, slip *SalarySlip) (*SalarySlip, error) {
	slip.Normalize()
	var result SalarySlip
	err := c.do(ctx, http.MethodPost, "/api/resource/Salary Slip", slip, &result)
	if err != nil {
		return nil, err
	}
	result.Normalize()
	return &result, nil
}

// CreatePayrollEntry creates a Payroll Entry in Frappe HR and submits it.
// The entry is inserted as a draft (the "status" field is computed
// server-side) and then submitted via docstatus=1 so the on_submit hook
// generates the employee salary slips.
func (c *Client) CreatePayrollEntry(ctx context.Context, pe *PayrollEntry) (*PayrollEntry, error) {
	pe.Normalize()

	// Build the create payload from explicit doctype fields only. The
	// requested employees go in the "employees" child table as row
	// objects ({"employee": <Employee doc name>}); sending them under
	// any other key leaves them out of the payroll run.
	create := map[string]any{
		"posting_date":      pe.PostingDate,
		"company":           pe.Company,
		"currency":          pe.Currency,
		"payroll_frequency": pe.PayrollFrequency,
		"start_date":        pe.StartDate,
		"end_date":          pe.EndDate,
	}
	if pe.Department != "" {
		create["department"] = pe.Department
	}
	details := pe.PayrollEmployeeDetails
	if len(details) == 0 {
		for _, empID := range pe.Employees {
			details = append(details, PayrollEmployeeDetail{Employee: empID})
		}
	}
	if len(details) > 0 {
		rows := make([]map[string]any, 0, len(details))
		for _, d := range details {
			rows = append(rows, map[string]any{"employee": d.Employee})
		}
		create["employees"] = rows
	}

	// cost_center, payroll_payable_account and exchange_rate are mandatory
	// on Payroll Entry and derive from the company record; resolve them
	// per run instead of requiring the caller to know them.
	var company struct {
		CostCenter                  string `json:"cost_center"`
		DefaultPayrollPayableAcct   string `json:"default_payroll_payable_account"`
		DefaultCurrency             string `json:"default_currency"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/resource/Company/"+url.PathEscape(pe.Company), nil, &company); err != nil {
		return nil, err
	}
	if company.CostCenter != "" {
		create["cost_center"] = company.CostCenter
	}
	if company.DefaultPayrollPayableAcct != "" {
		create["payroll_payable_account"] = company.DefaultPayrollPayableAcct
	}
	// Single-currency deployments (entry currency equals the company base
	// currency) settle at a 1:1 rate; other rates are not resolvable from
	// this service and must be provided by an upstream market data source.
	if pe.Currency == company.DefaultCurrency {
		create["exchange_rate"] = 1
	}

	var result PayrollEntry
	if err := c.do(ctx, http.MethodPost, "/api/resource/Payroll Entry", create, &result); err != nil {
		return nil, err
	}
	if result.Name == "" {
		result.Name = result.PayrollEntryID
	}
	if result.Name == "" {
		return nil, errors.New("frappe did not return a payroll entry name")
	}

	submitPayload := map[string]any{"docstatus": 1}
	if err := c.do(ctx, http.MethodPut, "/api/resource/Payroll Entry/"+result.Name, submitPayload, &result); err != nil {
		return nil, err
	}
	result.Status = "Submitted"
	result.Normalize()
	return &result, nil
}

// lookupPayrollEmployee returns the Frappe Employee document name mapped
// to an OCI employee ID via the oci_employee_id custom field, or "" when
// no such record exists.
func (c *Client) lookupPayrollEmployee(ctx context.Context, ociEmployeeID string) (string, error) {
	filterJSON, err := json.Marshal([][]any{{"oci_employee_id", "=", ociEmployeeID}})
	if err != nil {
		return "", err
	}
	path := "/api/resource/Employee?fields=[\"name\"]&filters=" + url.QueryEscape(string(filterJSON))
	var rows []struct {
		Name string `json:"name"`
	}
	if err := c.do(ctx, http.MethodGet, path, nil, &rows); err != nil {
		return "", err
	}
	if len(rows) > 0 {
		return rows[0].Name, nil
	}
	return "", nil
}

// ResolvePayrollEmployee returns the Frappe Employee document name for an
// OCI employee ID without creating a record; "" means unprovisioned.
func (c *Client) ResolvePayrollEmployee(ctx context.Context, ociEmployeeID string) (string, error) {
	return c.lookupPayrollEmployee(ctx, ociEmployeeID)
}

// EnsurePayrollEmployee returns the Frappe Employee document name for the
// given OCI employee ID, creating the record when it does not exist yet.
// dateOfBirth, dateOfJoining, and gender must be the employee's real
// attributes; creation is rejected when dateOfJoining is missing rather
// than writing invented personnel data into the HR system of record.
func (c *Client) EnsurePayrollEmployee(ctx context.Context, ociEmployeeID, displayName, company, dateOfBirth, dateOfJoining, gender string) (string, error) {
	if existing, err := c.lookupPayrollEmployee(ctx, ociEmployeeID); err != nil {
		return "", err
	} else if existing != "" {
		return existing, nil
	}

	parts := strings.SplitN(strings.TrimSpace(displayName), " ", 2)
	first := ociEmployeeID
	if len(parts) > 0 && parts[0] != "" {
		first = parts[0]
	}
	if strings.TrimSpace(dateOfJoining) == "" {
		return "", errors.New("date_of_joining is required to provision a payroll employee")
	}
	doc := map[string]any{
		"oci_employee_id": ociEmployeeID,
		"first_name":      first,
		"company":         company,
		"date_of_joining": strings.TrimSpace(dateOfJoining),
	}
	if strings.TrimSpace(dateOfBirth) != "" {
		doc["date_of_birth"] = strings.TrimSpace(dateOfBirth)
	}
	if strings.TrimSpace(gender) != "" {
		doc["gender"] = strings.TrimSpace(gender)
	}
	if len(parts) > 1 && parts[1] != "" {
		doc["last_name"] = parts[1]
	}

	var created struct {
		Name string `json:"name"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/resource/Employee", doc, &created); err != nil {
		return "", err
	}
	return created.Name, nil
}

// EnsureSalaryStructureAssignment guarantees an active Salary Structure
// Assignment covering fromDate exists for the given Frappe employee,
// creating one bound to the company's first active salary structure when
// missing.
func (c *Client) EnsureSalaryStructureAssignment(ctx context.Context, frappeEmployee, company, fromDate string) error {
	path := fmt.Sprintf("/api/resource/Salary Structure Assignment?fields=[\"name\",\"employee\",\"salary_structure\",\"from_date\",\"docstatus\"]&filters=[[\"employee\",\"=\",\"%s\"],[\"docstatus\",\"=\",1]]", frappeEmployee)
	var rows []struct {
		Name            string `json:"name"`
		Employee        string `json:"employee"`
		SalaryStructure string `json:"salary_structure"`
		FromDate        string `json:"from_date"`
		Docstatus       int    `json:"docstatus"`
	}
	if err := c.do(ctx, http.MethodGet, path, nil, &rows); err != nil {
		return err
	}
	for _, row := range rows {
		// Only submitted (docstatus=1) assignments are usable for payroll;
		// drafts and cancelled rows must not satisfy this check.
		if row.Docstatus == 1 && row.SalaryStructure != "" && row.FromDate <= fromDate {
			return nil
		}
	}

	var structures []struct {
		Name    string `json:"name"`
		Company string `json:"company"`
	}
	if err := c.do(ctx, http.MethodGet, `/api/resource/Salary Structure?fields=["name","company"]&filters=[["is_active","=","Yes"]]`, nil, &structures); err != nil {
		return err
	}
	structure := ""
	for _, s := range structures {
		if s.Company == company {
			structure = s.Name
			break
		}
	}
	if structure == "" && len(structures) > 0 {
		structure = structures[0].Name
	}
	if structure == "" {
		return errors.New("no active salary structure found in ERPNext")
	}

	doc := map[string]any{
		"employee":         frappeEmployee,
		"company":          company,
		"salary_structure": structure,
		"from_date":        fromDate,
	}
	var created struct {
		Name string `json:"name"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/resource/Salary Structure Assignment", doc, &created); err != nil {
		return err
	}
	if created.Name == "" {
		return errors.New("frappe did not return a salary structure assignment name")
	}
	// A draft assignment is not usable for payroll; submit it.
	return c.do(ctx, http.MethodPut, "/api/resource/Salary Structure Assignment/"+created.Name, map[string]any{"docstatus": 1}, &created)
}

// FinancialMetrics represents ERPNext General Ledger & Profit & Loss aggregated metrics.
type FinancialMetrics struct {
	Period            string  `json:"period"`
	Currency          string  `json:"currency"`
	TotalRevenue      float64 `json:"total_revenue"`
	OperatingExpenses float64 `json:"operating_expenses"`
	PayrollExpenses   float64 `json:"payroll_expenses"`
	NetProfit         float64 `json:"net_profit"`
	OperationalBurn   float64 `json:"operational_burn"`
	CashReserves      float64 `json:"cash_reserves"`
	RunwayMonths      float64 `json:"runway_months"`
}

// fetchAllPages fetches every page of a Frappe list endpoint, appending
// limit_start/limit_page_length until a short page is returned. Frappe
// defaults to 20 rows per page, so a single request silently truncates.
func fetchAllPages[T any](ctx context.Context, basePath string, pageSize int, do func(context.Context, string, string, any, any) error, dest *[]T) error {
	sep := "?"
	if strings.Contains(basePath, "?") {
		sep = "&"
	}
	for start := 0; ; start += pageSize {
		var page []T
		path := fmt.Sprintf("%s%slimit_start=%d&limit_page_length=%d", basePath, sep, start, pageSize)
		if err := do(ctx, http.MethodGet, path, nil, &page); err != nil {
			return err
		}
		*dest = append(*dest, page...)
		if len(page) < pageSize {
			return nil
		}
	}
}

// periodRange converts a "YYYY-MM" period into inclusive start/end dates.
func periodRange(period string) (string, string, error) {
	t, err := time.Parse("2006-01", period)
	if err != nil {
		return "", "", err
	}
	return t.Format("2006-01-02"), t.AddDate(0, 1, -1).Format("2006-01-02"), nil
}

// GetFinancialMetrics aggregates P&L, burn, and cash-reserve metrics for the
// given period ("YYYY-MM") from ERPNext general ledger entries, classified
// by account type.
func (c *Client) GetFinancialMetrics(ctx context.Context, period string) (*FinancialMetrics, error) {
	if period == "" {
		period = time.Now().UTC().Format("2006-01")
	}
	start, end, err := periodRange(period)
	if err != nil {
		return nil, fmt.Errorf("invalid period %q: %w", period, err)
	}

	var accounts []struct {
		Name        string `json:"name"`
		AccountName string `json:"account_name"`
		AccountType string `json:"account_type"`
		RootType    string `json:"root_type"`
	}
	if err := fetchAllPages(ctx, `/api/resource/Account?fields=["name","account_name","account_type","root_type"]`, 200, c.do, &accounts); err != nil {
		return nil, fmt.Errorf("failed to list accounts from ERPNext: %w", err)
	}

	type glRow struct {
		Account string  `json:"account"`
		Debit   float64 `json:"debit"`
		Credit  float64 `json:"credit"`
	}
	var rows []glRow
	path := fmt.Sprintf(`/api/resource/GL Entry?fields=["account","debit","credit"]&filters=[["posting_date","between",["%s","%s"]]]`, start, end)
	if err := fetchAllPages(ctx, path, 200, c.do, &rows); err != nil {
		return nil, fmt.Errorf("failed to query GL entries from ERPNext: %w", err)
	}
	// Cash reserves are cumulative balances through the period end, not
	// the month's movement, so fetch all postings up to end separately.
	var cashRows []glRow
	cashPath := fmt.Sprintf(`/api/resource/GL Entry?fields=["account","debit","credit"]&filters=[["posting_date","<=","%s"]]`, end)
	if err := fetchAllPages(ctx, cashPath, 200, c.do, &cashRows); err != nil {
		return nil, fmt.Errorf("failed to query GL entries for cash reserves from ERPNext: %w", err)
	}

	byName := make(map[string]struct {
		accountName string
		accountType string
		rootType    string
	}, len(accounts))
	for _, acct := range accounts {
		byName[acct.Name] = struct {
			accountName string
			accountType string
			rootType    string
		}{acct.AccountName, acct.AccountType, acct.RootType}
	}

	var revenue, opex, payroll, cash float64
	for _, row := range rows {
		info := byName[row.Account]
		switch info.rootType {
		case "Income":
			revenue += row.Credit - row.Debit
		case "Expense":
			expense := row.Debit - row.Credit
			name := strings.ToLower(info.accountName)
			if strings.Contains(name, "payroll") || strings.Contains(name, "salary") || strings.Contains(name, "employee") {
				payroll += expense
			} else {
				opex += expense
			}
		default:
		}
	}
	for _, row := range cashRows {
		switch byName[row.Account].accountType {
		case "Cash", "Bank":
			cash += row.Debit - row.Credit
		}
	}

	burn := opex + payroll
	netProfit := revenue - burn
	runway := 0.0
	if burn > 0 {
		runway = cash / burn
	}

	return &FinancialMetrics{
		Period:            period,
		Currency:          "USD",
		TotalRevenue:      revenue,
		OperatingExpenses: opex,
		PayrollExpenses:   payroll,
		NetProfit:         netProfit,
		OperationalBurn:   burn,
		CashReserves:      cash,
		RunwayMonths:      math.Round(runway*100) / 100,
	}, nil
}
