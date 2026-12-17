package internalbll

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/orange-cat-investments/oci/internal/saga"
	"github.com/orange-cat-investments/oci/pkg/authz/policy"
	internalbllv1 "github.com/orange-cat-investments/oci/pkg/gen/go/internal_bll/v1"
	workforcev1 "github.com/orange-cat-investments/oci/pkg/gen/go/workforce/v1"
	"github.com/orange-cat-investments/oci/pkg/grpcutil"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// employeeSagaSlot marks whether a saga is currently in flight for one
// employee.
type employeeSagaSlot struct {
	mu   sync.Mutex
	busy bool
}

// beginEmployeeSaga acquires the per-employee in-flight gate shared by
// the onboarding and offboarding entry points. It returns the release
// function (defer it) and whether the gate was acquired. A concurrent
// request for the same employee is answered with codes.Already instead
// of queuing: a duplicate webhook is idempotent, the in-flight run
// already covers the side effects, and queueing would only push the
// duplicate past the caller's HTTP deadline.
func (s *Server) beginEmployeeSaga(employeeID string) (func(), bool) {
	v, _ := s.employeeSagaSlots.LoadOrStore(employeeID, &employeeSagaSlot{})
	slot := v.(*employeeSagaSlot)
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.busy {
		return nil, false
	}
	slot.busy = true
	return func() {
		slot.mu.Lock()
		slot.busy = false
		slot.mu.Unlock()
	}, true
}

func (s *Server) GetEmployee(ctx context.Context, in *workforcev1.GetEmployeeRequest) (*workforcev1.GetEmployeeResponse, error) {
	if in.EmployeeID == "" {
		return nil, status.Error(codes.InvalidArgument, "employee_id is required")
	}
	if s.wfClient == nil {
		return nil, status.Error(codes.Unavailable, "workforce client not configured")
	}
	res, err := s.wfClient.GetEmployee(ctx, in)
	return res, s.logDomainError("workforce-api", "GetEmployee", err)
}

func (s *Server) ListEmployees(ctx context.Context, in *workforcev1.ListEmployeesRequest) (*workforcev1.ListEmployeesResponse, error) {
	if s.wfClient == nil {
		return &workforcev1.ListEmployeesResponse{}, nil
	}
	res, err := s.wfClient.ListEmployees(ctx, in)
	return res, s.logDomainError("workforce-api", "ListEmployees", err)
}

func (s *Server) OnboardEmployee(ctx context.Context, in *internalbllv1.OnboardEmployeeSagaRequest) (*internalbllv1.OnboardEmployeeSagaResponse, error) {
	empType := in.EmployeeType
	if empType == "" {
		empType = "human"
	}
	if in.FirstName == "" || (empType != "human" && empType != "feline") {
		return nil, status.Error(codes.InvalidArgument, "first_name and valid employee_type ('human' or 'feline') are required")
	}
	if s.wfClient == nil {
		return nil, status.Error(codes.Unavailable, "workforce client not configured")
	}

	if in.EmployeeID != "" {
		release, started := s.beginEmployeeSaga(in.EmployeeID)
		if !started {
			return nil, status.Error(codes.AlreadyExists, fmt.Sprintf("onboarding saga for employee %s is already in progress", in.EmployeeID))
		}
		defer release()
	}

	s.logger.Info("Executing OnboardingSaga", "first_name", in.FirstName, "type", empType)

	cs := in.CareSchedule
	if empType == "feline" && cs == nil {
		dietary := in.DietaryPlan
		if dietary == "" {
			dietary = "Standard balanced feline diet"
		}
		feeding := in.FeedingTimes
		if len(feeding) == 0 {
			feeding = []string{"08:00 AM", "05:00 PM"}
		}
		cs = &workforcev1.CareSchedule{
			DietaryPlan:          dietary,
			FeedingTimes:         feeding,
			EmergencyMedicalHold: false,
			CaretakerID:          in.CaretakerID,
		}
	}

	onboardResp, err := s.wfClient.OnboardEmployee(ctx, &workforcev1.OnboardEmployeeRequest{
		Employee: &workforcev1.Employee{
			EmployeeID:   in.EmployeeID,
			EmployeeType: empType,
			FirstName:    in.FirstName,
			LastName:     in.LastName,
			Email:        in.Email,
			RoleTitle:    in.RoleTitle,
			Department:   in.Department,
			Status:       "onboarding",
		},
		CareSchedule: cs,
	})
	if err != nil {
		return nil, err
	}
	created := onboardResp.Employee
	if created == nil {
		return nil, status.Error(codes.Internal, "workforce api returned nil employee")
	}

	username := strings.ToLower(in.FirstName)
	if in.LastName != "" {
		username = strings.ToLower(fmt.Sprintf("%s.%s", in.FirstName, in.LastName))
	}
	fullName := in.FirstName
	if in.LastName != "" {
		fullName = fmt.Sprintf("%s %s", in.FirstName, in.LastName)
	}
	email := in.Email
	if email == "" {
		email = fmt.Sprintf("%s@oci.local", username)
	}

	var vcsAcc *internalbllv1.VCSAccount
	var ws *internalbllv1.Workspace
	var hwAssets []internalbllv1.AssetAllocation
	if empType != "feline" {
		if s.vcsClient != nil {
			acc, vcsErr := s.vcsClient.ProvisionAccount(ctx, username, email, fullName, in.SSHKey)
			if vcsErr != nil {
				return nil, status.Error(codes.Unavailable, fmt.Sprintf("vcs account provisioning failed: %v", vcsErr))
			}
			if acc != nil {
				vcsAcc = &internalbllv1.VCSAccount{
					Username:  acc.Username,
					Email:     acc.Email,
					FullName:  acc.FullName,
					SSHKeyIDs: acc.SSHKeyIDs,
					Status:    acc.Status,
				}
			}
		}
		quota := in.StorageQuota
		if quota == "" {
			quota = "25 GB"
		}
		dept := in.Department
		if dept == "" {
			dept = "General"
		}
		ws = &internalbllv1.Workspace{
			Username:     username,
			Quota:        quota,
			GroupFolders: []string{"Company Shared", dept},
			Status:       "Active",
		}
		if s.hwClient != nil {
			assets, hwErr := s.hwClient.AssignInitialHardware(ctx, saga.HardwareAssignment{
				EmployeeID: created.EmployeeID,
				FirstName:  created.FirstName,
				LastName:   created.LastName,
				Email:      created.Email,
				RoleTitle:  in.RoleTitle,
				Department: in.Department,
			})
			if hwErr != nil {
				return nil, status.Error(codes.Unavailable, fmt.Sprintf("hardware provisioning failed: %v", hwErr))
			}
			for _, a := range assets {
				hwAssets = append(hwAssets, internalbllv1.AssetAllocation(a))
			}
		}
	}

	var taskNames []string
	if clResp, clErr := s.wfClient.ListOnboardingChecklist(ctx, &workforcev1.ListOnboardingChecklistRequest{EmployeeID: created.EmployeeID}); clErr == nil {
		for _, t := range clResp.Tasks {
			taskNames = append(taskNames, t.TaskName)
		}
	}
	if len(taskNames) == 0 {
		taskNames = []string{"Badge & Access Provisioning", "Workplace Safety & Compliance"}
		if empType == "feline" {
			taskNames = append(taskNames, "Preferred Perch Inspection", "Dietary & Care Schedule Setup")
		} else {
			taskNames = append(taskNames, "Forgejo Account Provisioning & SPIFFE ID Issuance")
		}
	}

	var storedCS *workforcev1.CareSchedule
	if empType == "feline" {
		if csResp, csErr := s.wfClient.GetCareSchedule(ctx, &workforcev1.GetCareScheduleRequest{FelineID: created.EmployeeID}); csErr == nil && csResp.CareSchedule != nil {
			storedCS = csResp.CareSchedule
		} else {
			storedCS = cs
		}
	}

	sagaRes := &internalbllv1.OnboardingResult{
		EmployeeID:     created.EmployeeID,
		IdpIdentityID:  fmt.Sprintf("idp-forgejo-%s", created.EmployeeID),
		Status:         created.Status,
		ChecklistTasks: taskNames,
		CareSchedule:   storedCS,
		VCSAccount:     vcsAcc,
		Workspace:      ws,
		HardwareAssets: hwAssets,
		Message:        "Employee onboarding saga completed successfully",
	}

	// Employee onboarding event is committed atomically in workforce.outbox_events
	// by workforce-api and relayed to RabbitMQ by oci-worker (Phase 10 / 7.40).
	return &internalbllv1.OnboardEmployeeSagaResponse{
		Employee:   created,
		SagaResult: sagaRes,
	}, nil
}

func (s *Server) OffboardEmployee(ctx context.Context, in *internalbllv1.OffboardEmployeeSagaRequest) (*internalbllv1.OffboardEmployeeSagaResponse, error) {
	if in.EmployeeID == "" {
		return nil, status.Error(codes.InvalidArgument, "employee_id is required")
	}
	if s.wfClient == nil {
		return nil, status.Error(codes.Unavailable, "workforce client not configured")
	}
	if err := s.authorizeWorkforce(ctx, "offboard_employee", policy.WorkforceResource{
		EmployeeID: in.EmployeeID,
	}); err != nil {
		return nil, err
	}
	release, started := s.beginEmployeeSaga(in.EmployeeID)
	if !started {
		return nil, status.Error(codes.AlreadyExists, fmt.Sprintf("offboarding saga for employee %s is already in progress", in.EmployeeID))
	}
	defer release()
	empResp, err := s.wfClient.GetEmployee(ctx, &workforcev1.GetEmployeeRequest{EmployeeID: in.EmployeeID})
	if err != nil || empResp.Employee == nil {
		return nil, fmt.Errorf("offboarding engine failed to fetch employee: %w", err)
	}
	emp := empResp.Employee

	targetStatus := in.TargetStatus
	if targetStatus == "" {
		targetStatus = "separated"
	}
	updResp, err := s.wfClient.UpdateEmployeeStatus(ctx, &workforcev1.UpdateEmployeeStatusRequest{
		EmployeeID: in.EmployeeID,
		Status:     targetStatus,
	})
	if err != nil {
		return nil, err
	}
	updated := emp
	if updResp.Employee != nil {
		updated = updResp.Employee
	}

	username := strings.ToLower(emp.FirstName)
	if emp.LastName != "" {
		username = strings.ToLower(fmt.Sprintf("%s.%s", emp.FirstName, emp.LastName))
	}
	if s.vcsClient != nil {
		if vcsErr := s.vcsClient.RevokeAccess(ctx, username); vcsErr != nil {
			return nil, status.Error(codes.Unavailable, fmt.Sprintf("vcs access revocation failed: %v", vcsErr))
		}
	}

	vaultPath := fmt.Sprintf("/compliance/vault/archives/%s-%d.tar.gz", in.EmployeeID, time.Now().Unix())
	var hwTickets *internalbllv1.AssetRecoverySummary
	if s.hwClient != nil {
		summary, hwErr := s.hwClient.CreateAssetRecoveryTickets(ctx, in.EmployeeID, in.Reason)
		if hwErr != nil {
			return nil, status.Error(codes.Unavailable, fmt.Sprintf("hardware recovery ticket creation failed: %v", hwErr))
		}
		if summary != nil {
			var assets []internalbllv1.AssetAllocation
			for _, a := range summary.Assets {
				assets = append(assets, internalbllv1.AssetAllocation{
					AssetTag:    a.AssetTag,
					Name:        a.Name,
					Category:    a.Category,
					StatusLabel: a.StatusLabel,
				})
			}
			hwTickets = &internalbllv1.AssetRecoverySummary{
				TicketID:   summary.TicketID,
				TotalItems: summary.TotalItems,
				Status:     summary.Status,
				Assets:     assets,
			}
		}
	}

	tradingHold := false
	careTransition := "Active feline care responsibilities transferred to designated veterinary medical staff"
	if emp.EmployeeType == "feline" {
		if mhResp, mhErr := s.wfClient.SetMedicalHold(ctx, &workforcev1.SetMedicalHoldRequest{FelineID: in.EmployeeID, EmergencyMedicalHold: true}); mhErr == nil && mhResp.CareSchedule != nil {
			tradingHold = mhResp.CareSchedule.EmergencyMedicalHold
		}
		careTransition = "Feline transitioned to senior veterinary medical hold"
	}

	res := &internalbllv1.OffboardingResult{
		EmployeeID:       updated.EmployeeID,
		Status:           updated.Status,
		IdentityRevoked:  true,
		SessionsRevoked:  true,
		StorageArchived:  true,
		ArchiveVaultPath: vaultPath,
		HardwareTickets:  hwTickets,
		TradingHoldState: tradingHold,
		CareTransition:   careTransition,
		Message:          fmt.Sprintf("Employee offboarded successfully with status %s", updated.Status),
	}
	s.recordAudit(ctx, "workforce.employee.offboarded", "employee", updated.EmployeeID, map[string]any{
		"employee_id":        updated.EmployeeID,
		"target_status":      updated.Status,
		"trading_hold_state": tradingHold,
		"reason":             in.Reason,
	})
	return &internalbllv1.OffboardEmployeeSagaResponse{SagaResult: res}, nil
}

func (s *Server) GetEmployeeLifecycle(ctx context.Context, in *internalbllv1.GetEmployeeLifecycleRequest) (*internalbllv1.GetEmployeeLifecycleResponse, error) {
	if in.EmployeeID == "" {
		return nil, status.Error(codes.InvalidArgument, "employee_id is required")
	}
	if s.wfClient == nil {
		return nil, status.Error(codes.Unavailable, "workforce client not configured")
	}
	empResp, err := s.wfClient.GetEmployee(ctx, &workforcev1.GetEmployeeRequest{EmployeeID: in.EmployeeID})
	if err != nil || empResp.Employee == nil {
		return nil, err
	}
	emp := empResp.Employee
	clResp, _ := s.wfClient.ListOnboardingChecklist(ctx, &workforcev1.ListOnboardingChecklistRequest{EmployeeID: in.EmployeeID})
	csResp, _ := s.wfClient.GetCareSchedule(ctx, &workforcev1.GetCareScheduleRequest{FelineID: in.EmployeeID})

	username := strings.ToLower(emp.FirstName)
	if emp.LastName != "" {
		username = strings.ToLower(fmt.Sprintf("%s.%s", emp.FirstName, emp.LastName))
	}
	var tasks []*workforcev1.OnboardingTask
	if clResp != nil {
		tasks = clResp.Tasks
	}
	var cs *workforcev1.CareSchedule
	if csResp != nil {
		cs = csResp.CareSchedule
	}
	return &internalbllv1.GetEmployeeLifecycleResponse{
		Employee:        emp,
		Status:          emp.Status,
		CareSchedule:    cs,
		Checklist:       tasks,
		VCSUsername:     username,
		WorkspaceQuota:  "25 GB",
		HardwareSummary: fmt.Sprintf("Standard IT asset allocation for %s", emp.RoleTitle),
	}, nil
}

func (s *Server) HandleHRWebhook(ctx context.Context, in *internalbllv1.HandleHRWebhookRequest) (*internalbllv1.HandleHRWebhookResponse, error) {
	event := strings.ToLower(in.Event)
	st := strings.ToLower(in.Status)

	if event == "employee_created" || st == "onboarding" {
		empType := in.EmployeeType
		if empType == "" {
			empType = "human"
		}
		firstName := in.FirstName
		if firstName == "" {
			firstName = "Employee"
		}
		res, err := s.OnboardEmployee(ctx, &internalbllv1.OnboardEmployeeSagaRequest{
			EmployeeID:   in.EmployeeID,
			EmployeeType: empType,
			FirstName:    firstName,
			LastName:     in.LastName,
			Email:        in.Email,
			RoleTitle:    in.RoleTitle,
			Department:   in.Department,
			DietaryPlan:  in.DietaryPlan,
			FeedingTimes: in.FeedingTimes,
		})
		if err != nil {
			return nil, err
		}
		return &internalbllv1.HandleHRWebhookResponse{
			Status:     "processed",
			Action:     "onboarding_saga_executed",
			OnboardRes: res.SagaResult,
		}, nil
	}

	if event == "employee_separated" || st == "separated" || st == "retired" {
		hrWebhookCtx := grpcutil.WithIncomingActor(ctx, grpcutil.ActorContext{
			ActorID: "system-frappe-hr-webhook",
			Role:    "hr",
		})
		res, err := s.OffboardEmployee(hrWebhookCtx, &internalbllv1.OffboardEmployeeSagaRequest{
			EmployeeID:   in.EmployeeID,
			Reason:       "Frappe HR webhook trigger",
			TargetStatus: st,
		})
		if err != nil {
			return nil, err
		}
		return &internalbllv1.HandleHRWebhookResponse{
			Status:      "processed",
			Action:      "offboarding_engine_executed",
			OffboardRes: res.SagaResult,
		}, nil
	}

	if in.EmployeeID != "" && in.Status != "" && s.wfClient != nil {
		updResp, err := s.wfClient.UpdateEmployeeStatus(ctx, &workforcev1.UpdateEmployeeStatusRequest{
			EmployeeID: in.EmployeeID,
			Status:     in.Status,
		})
		if err != nil {
			return nil, err
		}
		return &internalbllv1.HandleHRWebhookResponse{
			Status:          "processed",
			Action:          "employee_status_updated",
			EmployeeID:      in.EmployeeID,
			UpdatedEmployee: updResp.Employee,
		}, nil
	}

	return &internalbllv1.HandleHRWebhookResponse{
		Status: "ignored",
		Action: "no_matching_saga_trigger",
	}, nil
}

func (s *Server) GetFelineTarget(ctx context.Context, in *internalbllv1.GetFelineTargetRequest) (*internalbllv1.GetFelineTargetResponse, error) {
	target := "feline-observation-target"
	if s.wfClient != nil {
		emps, err := s.wfClient.ListEmployees(ctx, &workforcev1.ListEmployeesRequest{EmployeeType: "feline", Status: "active"})
		if err == nil && len(emps.Employees) > 0 {
			target = emps.Employees[0].EmployeeID
		}
	}
	return &internalbllv1.GetFelineTargetResponse{FelineID: target}, nil
}
