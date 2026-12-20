package employeebff

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	workforcev1 "github.com/orange-cat-investments/oci/pkg/gen/go/workforce/v1"
)

type fakeDirectory struct {
	employees []*workforcev1.Employee
	err       error
	calls     int
}

func (f *fakeDirectory) ListEmployees(_ context.Context, _ *workforcev1.ListEmployeesRequest) (*workforcev1.ListEmployeesResponse, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return &workforcev1.ListEmployeesResponse{Employees: f.employees}, nil
}

func TestDeriveRBACRole(t *testing.T) {
	cases := []struct {
		title, dept, want string
	}{
		{"Chief Veterinary Officer", "Feline Health & Welfare", "veterinary"},
		{"Head of Human & Feline Resources", "Workforce Operations", "hr"},
		{"Lead Facilities & Edge Telemetry Engineer", "Habitat Facilities & Infrastructure", "facilities"},
		{"Chief Investment Officer", "Investments", "investment"},
		{"Feline Behavioral Data Scientist", "Quant Research", "investment"},
		{"Platform Security & K8s Infrastructure Lead", "Platform Security & Infrastructure", "ops"},
		{"Junior Operations Associate", "Workforce Operations", "staff"},
		{"Software Developer", "Engineering & Platform Development", "engineering"},
		{"Principal Systems Architect & Senior Developer", "Engineering", "engineering"},
		{"", "Feline Health & Welfare", "veterinary"},
		{"Receptionist", "Front Desk", "staff"},
		{"", "", "staff"},
	}
	for _, tc := range cases {
		if got := deriveRBACRole(tc.title, tc.dept); got != tc.want {
			t.Errorf("deriveRBACRole(%q, %q) = %q, want %q", tc.title, tc.dept, got, tc.want)
		}
	}
}

func TestEstablishForgejoSessionUsesWorkforceRoleByEmail(t *testing.T) {
	store := NewSessionStore()
	h := NewAuthHandler(store, "https://forgejo.oci.local", false)
	h.directory = &fakeDirectory{employees: []*workforcev1.Employee{
		{EmployeeID: "11111111-1111-7111-8111-111111111111", EmployeeType: "human", FirstName: "Other", Email: "other@example.test", RoleTitle: "Software Developer", Status: "active"},
		{EmployeeID: "22222222-2222-7222-8222-222222222222", EmployeeType: "human", FirstName: "Vera", LastName: "Vet", Email: "Vera.Vet@Example.test", RoleTitle: "Chief Veterinary Officer", Department: "Feline Health & Welfare", Status: "active"},
	}}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/employee/auth/forgejo/login", strings.NewReader(`{}`))
	session, _, err := h.establishForgejoSession(rec, req, &forgejoUserProfile{Login: "vvet", Email: "vera.vet@example.test"})
	if err != nil {
		t.Fatalf("establishForgejoSession: %v", err)
	}
	if session.Role != "veterinary" {
		t.Fatalf("role = %q, want veterinary", session.Role)
	}
	if session.EmployeeID != "22222222-2222-7222-8222-222222222222" {
		t.Fatalf("employee ID = %q, want workforce employee ID", session.EmployeeID)
	}
	if session.Department != "Feline Health & Welfare" {
		t.Fatalf("department = %q", session.Department)
	}
	if session.Name != "Vera Vet" {
		t.Fatalf("name = %q, want workforce name when Forgejo full name empty", session.Name)
	}
}

func TestEstablishForgejoSessionIgnoresInactiveWorkforceRecords(t *testing.T) {
	h := NewAuthHandler(NewSessionStore(), "https://forgejo.oci.local", false)
	h.directory = &fakeDirectory{employees: []*workforcev1.Employee{
		{EmployeeID: "33333333-3333-7333-8333-333333333333", Email: "gone@example.test", RoleTitle: "Chief Veterinary Officer", Status: "offboarded"},
	}}
	session, _, err := h.establishForgejoSession(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil), &forgejoUserProfile{UserName: "gone", Email: "gone@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	if session.Role != "engineering" || session.EmployeeID != "emp-gone" {
		t.Fatalf("offboarded record must not grant its role, got role=%q id=%q", session.Role, session.EmployeeID)
	}
}

func TestEstablishForgejoSessionDirectoryFailureFallsBack(t *testing.T) {
	h := NewAuthHandler(NewSessionStore(), "https://forgejo.oci.local", false)
	dir := &fakeDirectory{err: errors.New("bll unavailable")}
	h.directory = dir
	session, _, err := h.establishForgejoSession(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil), &forgejoUserProfile{UserName: "bob", Email: "bob@example.test"})
	if err != nil {
		t.Fatalf("login must not fail when directory lookup fails: %v", err)
	}
	if dir.calls != 1 {
		t.Fatalf("expected one directory call, got %d", dir.calls)
	}
	if session.Role != "engineering" || session.EmployeeID != "emp-bob" {
		t.Fatalf("unexpected fallback session: role=%q id=%q", session.Role, session.EmployeeID)
	}
}

func TestEstablishForgejoSessionAdminStaysAdmin(t *testing.T) {
	h := NewAuthHandler(NewSessionStore(), "https://forgejo.oci.local", false)
	h.directory = &fakeDirectory{employees: []*workforcev1.Employee{
		{EmployeeID: "44444444-4444-7444-8444-444444444444", Email: "root@example.test", RoleTitle: "Head of Human & Feline Resources", Department: "Workforce Operations", Status: "active"},
	}}
	session, _, err := h.establishForgejoSession(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil), &forgejoUserProfile{UserName: "root", Email: "root@example.test", IsAdmin: true})
	if err != nil {
		t.Fatal(err)
	}
	if session.Role != "admin" {
		t.Fatalf("Forgejo site admin must keep admin role, got %q", session.Role)
	}
	if session.EmployeeID != "44444444-4444-7444-8444-444444444444" {
		t.Fatalf("admin should still bind to workforce employee ID, got %q", session.EmployeeID)
	}
}

func TestEstablishForgejoSessionNormalizesLoginField(t *testing.T) {
	h := NewAuthHandler(NewSessionStore(), "https://forgejo.oci.local", false)
	session, _, err := h.establishForgejoSession(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil), &forgejoUserProfile{Login: "marcus", Email: "marcus@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	if session.EmployeeID != "emp-marcus" {
		t.Fatalf("employee ID = %q, want emp-marcus (login must populate username)", session.EmployeeID)
	}
	if session.Name != "marcus" {
		t.Fatalf("name = %q, want login fallback", session.Name)
	}
}
