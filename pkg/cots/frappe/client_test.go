package frappe

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestFrappeClient_CreateAndApproveTimesheet(t *testing.T) {
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		// Verify authorization header format
		auth := r.Header.Get("Authorization")
		if auth != "token test-key:test-secret" {
			t.Errorf("unexpected authorization header: %s", auth)
		}

		if r.Method == http.MethodPost && r.URL.Path == "/api/resource/Timesheet" {
			var body Timesheet
			_ = json.NewDecoder(r.Body).Decode(&body)
			body.Name = "TS-2026-0001"
			body.Status = "Draft"
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": body})
			return
		}

		if r.Method == http.MethodPut && r.URL.Path == "/api/resource/Timesheet/TS-2026-0001" {
			res := Timesheet{
				Name:       "TS-2026-0001",
				Employee:   "emp-human-bob",
				Status:     "Approved",
				TotalHours: 8.0,
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": res})
			return
		}

		if r.Method == http.MethodGet && r.URL.Path == "/api/resource/Salary Slip" {
			slips := []SalarySlip{
				{
					Name:         "SAL-SLIP-001",
					Employee:     "emp-human-bob",
					EmployeeName: "Bob Builder",
					GrossPay:     5000.0,
					NetPay:       4200.0,
					Status:       "Submitted",
				},
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": slips})
			return
		}

		if r.Method == http.MethodGet && r.URL.Path == "/api/resource/Salary Slip/SAL-SLIP-001" {
			slip := SalarySlip{
				Name:            "SAL-SLIP-001",
				Employee:        "emp-human-bob",
				EmployeeName:    "Bob Builder",
				PostingDate:     "2026-10-15",
				GrossPay:        5000.0,
				TotalDeductions: 800.0,
				NetPay:          4200.0,
				Status:          "Submitted",
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": slip})
			return
		}

		if r.Method == http.MethodPost && r.URL.Path == "/api/resource/Payroll Entry" {
			rawBody, _ := io.ReadAll(r.Body)
			var raw map[string]any
			_ = json.Unmarshal(rawBody, &raw)
			// Employees must be sent as child-table row objects under
			// "employees", never under the legacy key or as bare strings.
			if _, ok := raw["payroll_employee_details"]; ok {
				t.Errorf("create payload must not carry 'payroll_employee_details': %v", raw)
			}
			rows, _ := raw["employees"].([]any)
			if len(rows) != 1 {
				t.Fatalf("expected one employees child row, got %v", raw["employees"])
			}
			if row, _ := rows[0].(map[string]any); row["employee"] != "HR-EMP-00001" {
				t.Errorf("unexpected employees child row: %v", rows[0])
			}
			if raw["cost_center"] == nil || raw["payroll_payable_account"] == nil || raw["exchange_rate"] == nil {
				t.Errorf("create payload missing company-derived mandatory fields: %v", raw)
			}
			if pd, _ := raw["posting_date"].(string); pd == "" {
				t.Errorf("create payload missing mandatory posting_date: %v", raw)
			}
			pe := PayrollEntry{}
			_ = json.Unmarshal(rawBody, &pe)
			pe.Name = "PAY-2026-10"
			pe.Status = "Draft"
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": pe})
			return
		}

		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/resource/Company/") {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"cost_center":                     "Main - OCI",
				"default_payroll_payable_account": "Payroll Payable - OCI",
				"default_currency":                "USD",
			}})
			return
		}

		if r.Method == http.MethodPut && r.URL.Path == "/api/resource/Payroll Entry/PAY-2026-10" {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["docstatus"] != float64(1) {
				t.Errorf("expected submission docstatus 1, got %v", body["docstatus"])
			}
			pe := PayrollEntry{
				Name:                 "PAY-2026-10",
				Status:               "Submitted",
				SalarySlipsCreated:   3,
				SalarySlipsSubmitted: 3,
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": pe})
			return
		}

		http.NotFound(w, r)
	}))
	defer mockServer.Close()

	client := NewClient(Config{
		BaseURL:   mockServer.URL,
		APIKey:    "test-key",
		APISecret: "test-secret",
	})

	ctx := context.Background()

	// 1. Create Timesheet
	ts, err := client.CreateTimesheet(ctx, &Timesheet{
		Employee:   "emp-human-bob",
		StartDate:  "2026-10-15",
		EndDate:    "2026-10-15",
		TotalHours: 8.0,
	})
	if err != nil {
		t.Fatalf("failed to create timesheet: %v", err)
	}
	if ts.Name != "TS-2026-0001" {
		t.Errorf("expected timesheet name TS-2026-0001, got %s", ts.Name)
	}

	// 2. Approve Timesheet
	approved, err := client.ApproveTimesheet(ctx, ts.Name)
	if err != nil {
		t.Fatalf("failed to approve timesheet: %v", err)
	}
	if approved.Status != "Approved" {
		t.Errorf("expected status Approved, got %s", approved.Status)
	}

	// 3. Get Salary Slips
	slips, err := client.GetSalarySlips(ctx, "emp-human-bob")
	if err != nil {
		t.Fatalf("failed to get salary slips: %v", err)
	}
	if len(slips) != 1 || slips[0].NetPay != 4200.0 {
		t.Errorf("unexpected salary slips: %+v", slips)
	}

	// 4. Get Salary Slip by ID
	singleSlip, err := client.GetSalarySlip(ctx, "SAL-SLIP-001")
	if err != nil {
		t.Fatalf("failed to get single salary slip: %v", err)
	}
	if singleSlip.Name != "SAL-SLIP-001" || singleSlip.NetPay != 4200.0 {
		t.Errorf("unexpected single salary slip: %+v", singleSlip)
	}

	// 5. Create Payroll Entry (draft insert followed by submission)
	pe, err := client.CreatePayrollEntry(ctx, &PayrollEntry{
		StartDate: "2026-10-01",
		EndDate:   "2026-10-31",
		Employees: []string{"EMP-00001"},
		DisplayNames: map[string]string{
			"EMP-00001": "Bob Builder",
		},
		PayrollEmployeeDetails: []PayrollEmployeeDetail{{Employee: "HR-EMP-00001"}},
	})
	if err != nil {
		t.Fatalf("failed to create payroll entry: %v", err)
	}
	if pe.Name != "PAY-2026-10" || pe.SalarySlipsCreated != 3 {
		t.Errorf("unexpected payroll entry result: %+v", pe)
	}
	if pe.Status != "Submitted" {
		t.Errorf("expected submitted payroll entry, got %s", pe.Status)
	}
}

func TestFrappeClient_ApproveTimesheetPayload(t *testing.T) {
	var captured map[string]any
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPut && r.URL.Path == "/api/resource/Timesheet/TS-1" {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &captured)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": Timesheet{Name: "TS-1", Status: "Submitted"}})
			return
		}
		http.NotFound(w, r)
	}))
	defer mockServer.Close()

	client := NewClient(Config{BaseURL: mockServer.URL})
	if _, err := client.ApproveTimesheet(context.Background(), "TS-1"); err != nil {
		t.Fatalf("approve failed: %v", err)
	}
	if captured == nil {
		t.Fatal("PUT body was not captured")
	}
	if _, hasStatus := captured["status"]; hasStatus {
		t.Errorf("approval payload must not write the read-only status field, got %v", captured)
	}
	if captured["docstatus"] != float64(1) {
		t.Errorf("expected docstatus 1, got %v", captured["docstatus"])
	}
}

func TestFrappeClient_APIErrorTyping(t *testing.T) {
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"exc_type": "DoesNotExistError", "exc": "DocType Salary Slip not found"})
	}))
	defer mockServer.Close()

	client := NewClient(Config{BaseURL: mockServer.URL})
	_, err := client.GetSalarySlips(context.Background(), "emp-x")
	if err == nil {
		t.Fatal("expected error for 404 response")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *APIError, got %T", err)
	}
	if apiErr.StatusCode != http.StatusNotFound {
		t.Errorf("expected status 404, got %d", apiErr.StatusCode)
	}
}

func TestFrappeClient_GetFinancialMetrics(t *testing.T) {
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource/Account":
			accounts := []map[string]any{
				{"name": "acc-income-1", "account_name": "Consulting Income - OCI", "account_type": "Income Account", "root_type": "Income"},
				{"name": "acc-exp-1", "account_name": "Office Expenses - OCI", "account_type": "Indirect Expense", "root_type": "Expense"},
				{"name": "acc-payroll-1", "account_name": "Payroll - OCI", "account_type": "Direct Expense", "root_type": "Expense"},
				{"name": "acc-bank-1", "account_name": "Bank - OCI", "account_type": "Bank", "root_type": "Asset"},
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": accounts})
			return
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource/GL Entry":
			rows := []map[string]any{
				{"account": "acc-income-1", "debit": 0.0, "credit": 1500000.0},
				{"account": "acc-exp-1", "debit": 300000.0, "credit": 0.0},
				{"account": "acc-payroll-1", "debit": 400000.0, "credit": 0.0},
				{"account": "acc-bank-1", "debit": 10000000.0, "credit": 0.0},
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": rows})
			return
		}
		http.NotFound(w, r)
	}))
	defer mockServer.Close()

	client := NewClient(Config{
		BaseURL:   mockServer.URL,
		APIKey:    "test-key",
		APISecret: "test-secret",
	})

	ctx := context.Background()
	metrics, err := client.GetFinancialMetrics(ctx, "2026-10")
	if err != nil {
		t.Fatalf("failed to get financial metrics: %v", err)
	}
	if metrics.TotalRevenue != 1500000.0 {
		t.Errorf("expected revenue 1500000, got %v", metrics.TotalRevenue)
	}
	if metrics.OperatingExpenses != 300000.0 {
		t.Errorf("expected opex 300000, got %v", metrics.OperatingExpenses)
	}
	if metrics.PayrollExpenses != 400000.0 {
		t.Errorf("expected payroll 400000, got %v", metrics.PayrollExpenses)
	}
	if metrics.NetProfit != 800000.0 {
		t.Errorf("expected net profit 800000, got %v", metrics.NetProfit)
	}
	if metrics.CashReserves != 10000000.0 {
		t.Errorf("expected cash 10000000, got %v", metrics.CashReserves)
	}
	if metrics.RunwayMonths != 14.29 {
		t.Errorf("expected runway 14.29, got %v", metrics.RunwayMonths)
	}

	// Test error when endpoint is unreachable
	errorClient := NewClient(Config{
		BaseURL: "http://invalid-endpoint.local",
	})
	_, err = errorClient.GetFinancialMetrics(ctx, "2026-10")
	if err == nil {
		t.Fatalf("expected error from unreachable endpoint, got nil")
	}
}

func TestFrappeClient_GetFinancialMetrics_Paginates(t *testing.T) {
	page := func(items []map[string]any, r *http.Request) []map[string]any {
		start, _ := strconv.Atoi(r.URL.Query().Get("limit_start"))
		length, _ := strconv.Atoi(r.URL.Query().Get("limit_page_length"))
		if start >= len(items) {
			return []map[string]any{}
		}
		end := start + length
		if end > len(items) {
			end = len(items)
		}
		return items[start:end]
	}
	accounts := make([]map[string]any, 0, 201)
	for i := 0; i < 200; i++ {
		accounts = append(accounts, map[string]any{"name": "acc-" + strconv.Itoa(i), "account_name": "Misc - OCI", "account_type": "Indirect Expense", "root_type": "Expense"})
	}
	accounts = append(accounts, map[string]any{"name": "acc-income-last", "account_name": "Income - OCI", "account_type": "Income Account", "root_type": "Income"})
	rows := []map[string]any{
		{"account": "acc-income-last", "debit": 0.0, "credit": 42.0},
	}
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/resource/Account":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": page(accounts, r)})
		case "/api/resource/GL Entry":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": page(rows, r)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockServer.Close()
	client := NewClient(Config{BaseURL: mockServer.URL})
	metrics, err := client.GetFinancialMetrics(context.Background(), "2026-10")
	if err != nil {
		t.Fatalf("failed: %v", err)
	}
	if metrics.TotalRevenue != 42.0 {
		t.Errorf("expected revenue from second account page 42, got %v", metrics.TotalRevenue)
	}
}

func TestFrappeClient_GetFinancialMetrics_CashReservesCumulative(t *testing.T) {
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/resource/Account":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
				{"name": "acc-exp-1", "account_name": "Office Expenses - OCI", "account_type": "Indirect Expense", "root_type": "Expense"},
				{"name": "acc-bank-1", "account_name": "Bank - OCI", "account_type": "Bank", "root_type": "Asset"},
			}})
		case "/api/resource/GL Entry":
			if strings.Contains(r.URL.Query().Get("filters"), `"<="`) {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
					{"account": "acc-bank-1", "debit": 100000.0, "credit": 0.0},
					{"account": "acc-bank-1", "debit": 0.0, "credit": 10000.0},
				}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
				{"account": "acc-exp-1", "debit": 10000.0, "credit": 0.0},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockServer.Close()
	client := NewClient(Config{BaseURL: mockServer.URL})
	metrics, err := client.GetFinancialMetrics(context.Background(), "2026-10")
	if err != nil {
		t.Fatalf("failed: %v", err)
	}
	if metrics.CashReserves != 90000.0 {
		t.Errorf("expected cumulative cash reserves 90000, got %v", metrics.CashReserves)
	}
	if metrics.OperatingExpenses != 10000.0 {
		t.Errorf("expected period opex 10000, got %v", metrics.OperatingExpenses)
	}
	if metrics.RunwayMonths != 9.0 {
		t.Errorf("expected runway 9, got %v", metrics.RunwayMonths)
	}
}

func TestFrappeClient_EnsurePayrollEmployee(t *testing.T) {
	var created bool
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource/Employee":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{}})
			return
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource/Employee":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["oci_employee_id"] != "emp-human-bob" || body["first_name"] != "Bob" ||
				body["date_of_joining"] != "2026-01-15" || body["date_of_birth"] != "1988-04-02" || body["gender"] != "Male" {
				t.Errorf("unexpected employee create payload: %v", body)
			}
			created = true
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"name": "EMP-00042"}})
			return
		}
		http.NotFound(w, r)
	}))
	defer mockServer.Close()

	client := NewClient(Config{BaseURL: mockServer.URL})
	name, err := client.EnsurePayrollEmployee(context.Background(), "emp-human-bob", "Bob Builder", "Orange Cat Investments LLC", "1988-04-02", "2026-01-15", "Male")
	if err != nil {
		t.Fatalf("ensure employee failed: %v", err)
	}
	if name != "EMP-00042" || !created {
		t.Errorf("expected created employee EMP-00042, got %q (created=%v)", name, created)
	}
}

func TestFrappeClient_EnsureSalaryStructureAssignment(t *testing.T) {
	var calls []string
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource/Salary Structure Assignment":
			if !strings.Contains(r.URL.Query().Get("filters"), `"docstatus"`) {
				t.Errorf("assignment lookup must filter on docstatus")
			}
			calls = append(calls, "list")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{}})
			return
		case r.Method == http.MethodPut && r.URL.Path == "/api/resource/Salary Structure Assignment/SSA-1":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["docstatus"] != float64(1) {
				t.Errorf("expected submit docstatus 1, got %v", body["docstatus"])
			}
			calls = append(calls, "submit")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"name": "SSA-1", "docstatus": 1}})
			return
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource/Salary Structure":
			// is_active is a Select (Yes/No) in hrms v15; the real API
			// returns nothing when filtered with the numeric 1.
			if !strings.Contains(r.URL.Query().Get("filters"), `"Yes"`) {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
				{"name": "SAL-ST-001", "company": "Other Co"},
				{"name": "SAL-ST-OCI", "company": "Orange Cat Investments LLC"},
			}})
			return
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource/Salary Structure Assignment":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["salary_structure"] != "SAL-ST-OCI" {
				t.Errorf("expected company-matched structure SAL-ST-OCI, got %v", body["salary_structure"])
			}
			calls = append(calls, "create")
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"name": "SSA-1"}})
			return
		}
		http.NotFound(w, r)
	}))
	defer mockServer.Close()

	client := NewClient(Config{BaseURL: mockServer.URL})
	if err := client.EnsureSalaryStructureAssignment(context.Background(), "EMP-00042", "Orange Cat Investments LLC", "2026-10-01"); err != nil {
		t.Fatalf("ensure assignment failed: %v", err)
	}
	if len(calls) != 3 || calls[1] != "create" || calls[2] != "submit" {
		t.Errorf("expected list+create+submit, got %v", calls)
	}
}

func TestFrappeClient_EnsureSalaryStructureAssignment_NoCompanyMatch(t *testing.T) {
	created := false
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource/Salary Structure Assignment":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource/Salary Structure":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
				{"name": "SAL-ST-OTHER", "company": "Other Co"},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource/Salary Structure Assignment":
			created = true
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"name": "SSA-1"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockServer.Close()

	client := NewClient(Config{BaseURL: mockServer.URL})
	err := client.EnsureSalaryStructureAssignment(context.Background(), "EMP-00042", "Orange Cat Investments LLC", "2026-10-01")
	if err == nil || !strings.Contains(err.Error(), "no active salary structure") {
		t.Fatalf("expected no-active-salary-structure error, got %v", err)
	}
	if created {
		t.Error("must not create an assignment from another company's structure")
	}
}
