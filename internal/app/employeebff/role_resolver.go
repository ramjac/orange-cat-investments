package employeebff

import (
	"context"
	"log/slog"
	"strings"
	"time"

	workforcev1 "github.com/orange-cat-investments/oci/pkg/gen/go/workforce/v1"
)

// employeeDirectory is the consumer-side slice of the Internal BLL client used
// to resolve an authenticated Forgejo identity to its workforce system-of-record
// employee (real employee ID, RBAC role, and department).
type employeeDirectory interface {
	ListEmployees(ctx context.Context, in *workforcev1.ListEmployeesRequest) (*workforcev1.ListEmployeesResponse, error)
}

// workforceIdentity is the resolved workforce profile for an authenticated employee.
type workforceIdentity struct {
	EmployeeID string
	Name       string
	Role       string
	Department string
}

const directoryLookupTimeout = 2 * time.Second

// lookupWorkforceIdentity finds the active (or onboarding) human employee whose
// workforce email matches the authenticated identity's email. It returns
// ok=false when no directory is configured, the email is empty, the lookup
// fails, or no matching employee exists. Login never fails because of it.
func lookupWorkforceIdentity(ctx context.Context, dir employeeDirectory, email string) (workforceIdentity, bool) {
	email = strings.TrimSpace(email)
	if dir == nil || email == "" {
		return workforceIdentity{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, directoryLookupTimeout)
	defer cancel()

	resp, err := dir.ListEmployees(ctx, &workforcev1.ListEmployeesRequest{EmployeeType: "human"})
	if err != nil {
		slog.Warn("workforce directory lookup failed; falling back to default employee role", "error", err)
		return workforceIdentity{}, false
	}
	if resp == nil {
		return workforceIdentity{}, false
	}
	for _, emp := range resp.Employees {
		if emp == nil {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(emp.Email), email) {
			continue
		}
		switch emp.Status {
		case "active", "onboarding":
		default:
			continue
		}
		name := strings.TrimSpace(emp.FirstName + " " + emp.LastName)
		return workforceIdentity{
			EmployeeID: emp.EmployeeID,
			Name:       name,
			Role:       deriveRBACRole(emp.RoleTitle, emp.Department),
			Department: emp.Department,
		}, true
	}
	return workforceIdentity{}, false
}

// roleKeywordRules maps job-title / department keywords to the RBAC role
// vocabulary consumed by RequireRoleMiddleware and the OPA policies. Rules are
// evaluated in order; the role title is checked before the department so a
// specific title (e.g. "Chief Veterinary Officer") wins over a broad department.
var roleKeywordRules = []struct {
	role     string
	keywords []string
}{
	{"veterinary", []string{"veterinar", "feline health"}},
	{"hr", []string{"human resources", "human & feline resources", "people operations", "hr "}},
	{"facilities", []string{"facilit", "habitat"}},
	{"investment", []string{"investment", "quant", "data scien", "portfolio"}},
	{"ops", []string{"security", "infrastructure", "site reliability"}},
	{"staff", []string{"junior", "associate", "intern", "trainee"}},
	{"engineering", []string{"engineer", "developer", "architect", "software"}},
}

// deriveRBACRole classifies a workforce role title and department into an RBAC
// role. Unclassified employees receive the least-privileged "staff" role.
func deriveRBACRole(roleTitle, department string) string {
	for _, field := range []string{roleTitle, department} {
		f := strings.ToLower(field) + " "
		if strings.TrimSpace(f) == "" {
			continue
		}
		for _, rule := range roleKeywordRules {
			for _, kw := range rule.keywords {
				if strings.Contains(f, kw) {
					return rule.role
				}
			}
		}
	}
	return "staff"
}
