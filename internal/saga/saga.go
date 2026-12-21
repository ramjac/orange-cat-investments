package saga

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/orange-cat-investments/oci/internal/repository/workforce"
	wfService "github.com/orange-cat-investments/oci/internal/service/workforce"
	envelope "github.com/orange-cat-investments/oci/pkg/envelope"
	internalbllv1 "github.com/orange-cat-investments/oci/pkg/gen/go/internal_bll/v1"
	"github.com/orange-cat-investments/oci/pkg/telemetry"
)

type EventEnvelope[T any] struct {
	EventID       string    `json:"event_id"`
	EventType     string    `json:"event_type"`
	OccurredAt    time.Time `json:"occurred_at"`
	CorrelationID string    `json:"correlation_id"`
	Payload       T         `json:"payload"`
}

// VCSAccount represents a developer account provisioned in VCS (Forgejo).
type VCSAccount = internalbllv1.VCSAccount

// Workspace represents an intranet/storage workspace provisioned in Nextcloud.
type Workspace = internalbllv1.Workspace

// AssetAllocation represents an IT hardware asset assigned in Snipe-IT.
type AssetAllocation = internalbllv1.AssetAllocation

// AssetRecoverySummary represents equipment recovery tickets generated upon departure.
type AssetRecoverySummary = internalbllv1.AssetRecoverySummary

// VCSClient defines source control and developer account operations.
type VCSClient interface {
	ProvisionAccount(ctx context.Context, username, email, fullName, sshKey string) (*VCSAccount, error)
	RevokeAccess(ctx context.Context, username string) error
}

// WorkspaceClient defines intranet and document storage operations.
type WorkspaceClient interface {
	ProvisionWorkspace(ctx context.Context, username, email, department, quota string) (*Workspace, error)
	LockAndArchiveStorage(ctx context.Context, username, vaultPath string) error
}

// HardwareAssignment carries the workforce employee identity used to map COTS
// hardware inventory records (Snipe-IT users/assets) to the employee.
type HardwareAssignment struct {
	EmployeeID string
	FirstName  string
	LastName   string
	Email      string
	RoleTitle  string
	Department string
}

// HardwareClient defines IT hardware inventory operations.
type HardwareClient interface {
	AssignInitialHardware(ctx context.Context, assignment HardwareAssignment) ([]AssetAllocation, error)
	CreateAssetRecoveryTickets(ctx context.Context, employeeID, reason string) (*AssetRecoverySummary, error)
}

// AuthRevoker defines session and token revocation operations.
type AuthRevoker interface {
	RevokeEmployeeSessions(ctx context.Context, employeeID string) error
	RevokeOAuthTokens(ctx context.Context, employeeID string) error
}

// HRClient defines employee lifecycle synchronization with Frappe HR.
type HRClient interface {
	UpdateEmployeeStatus(ctx context.Context, employeeID, status string) error
	LogSeparation(ctx context.Context, employeeID, departureDate, reason string) error
}

type OnboardingRequest struct {
	EmployeeID   string   `json:"employee_id,omitempty"`
	EmployeeType string   `json:"employee_type"`
	FirstName    string   `json:"first_name"`
	LastName     string   `json:"last_name,omitempty"`
	Email        string   `json:"email,omitempty"`
	RoleTitle    string   `json:"role_title"`
	Department   string   `json:"department"`
	DietaryPlan  string   `json:"dietary_plan,omitempty"`
	FeedingTimes []string `json:"feeding_times,omitempty"`
	CaretakerID  string   `json:"caretaker_id,omitempty"`
	SSHKey       string   `json:"ssh_key,omitempty"`
	StorageQuota string   `json:"storage_quota,omitempty"`
}

type OnboardingResult struct {
	EmployeeID     string                  `json:"employee_id"`
	IdpIdentityID  string                  `json:"idp_identity_id"`
	Status         string                  `json:"status"`
	ChecklistTasks []string                `json:"checklist_tasks"`
	CareSchedule   *workforce.CareSchedule `json:"care_schedule,omitempty"`
	VCSAccount     *VCSAccount             `json:"vcs_account,omitempty"`
	Workspace      *Workspace              `json:"workspace,omitempty"`
	HardwareAssets []AssetAllocation       `json:"hardware_assets,omitempty"`
	Message        string                  `json:"message"`
}

type OffboardingRequest struct {
	EmployeeID   string `json:"employee_id"`
	Reason       string `json:"reason,omitempty"`
	TargetStatus string `json:"target_status,omitempty"` // "separated" or "retired"
}

type OffboardingResult struct {
	EmployeeID       string                `json:"employee_id"`
	Status           string                `json:"status"`
	IdentityRevoked  bool                  `json:"identity_revoked"`
	SessionsRevoked  bool                  `json:"sessions_revoked"`
	StorageArchived  bool                  `json:"storage_archived"`
	ArchiveVaultPath string                `json:"archive_vault_path,omitempty"`
	HardwareTickets  *AssetRecoverySummary `json:"hardware_tickets,omitempty"`
	TradingHoldState bool                  `json:"trading_hold_state"`
	CareTransition   string                `json:"care_transition,omitempty"`
	Message          string                `json:"message"`
}

type OnboardingSaga struct {
	wfSvc     wfService.Service
	publisher message.Publisher
	logger    *slog.Logger
	vcsClient VCSClient
	wsClient  WorkspaceClient
	hwClient  HardwareClient
}

func NewOnboardingSaga(wfSvc wfService.Service, publisher message.Publisher, logger *slog.Logger) *OnboardingSaga {
	return NewOnboardingSagaWithIntegrations(wfSvc, publisher, nil, nil, nil, logger)
}

func NewOnboardingSagaWithIntegrations(wfSvc wfService.Service, publisher message.Publisher, vcs VCSClient, ws WorkspaceClient, hw HardwareClient, logger *slog.Logger) *OnboardingSaga {
	if logger == nil {
		logger = slog.Default()
	}
	if vcs == nil {
		vcs = NewForgejoVCSAdapter(nil)
	}
	if ws == nil {
		ws = NewNextcloudWorkspaceAdapter(nil)
	}
	if hw == nil {
		hw = NewSnipeITHardwareAdapter(nil)
	}
	return &OnboardingSaga{
		wfSvc:     wfSvc,
		publisher: publisher,
		logger:    logger,
		vcsClient: vcs,
		wsClient:  ws,
		hwClient:  hw,
	}
}

func (s *OnboardingSaga) Execute(ctx context.Context, req OnboardingRequest) (*OnboardingResult, error) {
	s.logger.Info("Executing OnboardingSaga", "first_name", req.FirstName, "type", req.EmployeeType)

	emp := &workforce.Employee{
		EmployeeID:   req.EmployeeID,
		EmployeeType: req.EmployeeType,
		FirstName:    req.FirstName,
		RoleTitle:    req.RoleTitle,
		Department:   req.Department,
		Status:       "onboarding",
	}
	if req.LastName != "" {
		emp.LastName = &req.LastName
	}
	if req.Email != "" {
		emp.Email = &req.Email
	}

	cs := s.buildCareSchedule(ctx, req)

	created, err := s.wfSvc.OnboardEmployee(ctx, emp, cs)
	if err != nil {
		telemetry.RecordOnboardingAttempt(ctx, false)
		return nil, fmt.Errorf("onboarding saga failed to create employee: %w", err)
	}

	idpID := fmt.Sprintf("idp-forgejo-%s", created.EmployeeID)
	username, fullName, email := deriveUserCredentials(req)

	vcsAcc, ws, hwAssets := s.provisionITResources(ctx, req, created.EmployeeID, username, email, fullName)

	taskNames := s.getChecklistTasks(ctx, req, created.EmployeeID)

	storedCS, _ := s.wfSvc.GetCareSchedule(ctx, created.EmployeeID)

	result := &OnboardingResult{
		EmployeeID:     created.EmployeeID,
		IdpIdentityID:  idpID,
		Status:         created.Status,
		ChecklistTasks: taskNames,
		CareSchedule:   storedCS,
		VCSAccount:     vcsAcc,
		Workspace:      ws,
		HardwareAssets: hwAssets,
		Message:        "Employee onboarding saga completed successfully",
	}

	s.publishOnboardingEvent(ctx, req, result)

	telemetry.RecordOnboardingAttempt(ctx, true)
	return result, nil
}

func (s *OnboardingSaga) buildCareSchedule(ctx context.Context, req OnboardingRequest) *workforce.CareSchedule {
	if req.EmployeeType != "feline" {
		return nil
	}
	dietary := req.DietaryPlan
	if dietary == "" {
		dietary = "Standard balanced feline diet"
	}
	feedingTimes := req.FeedingTimes
	if len(feedingTimes) == 0 {
		feedingTimes = []string{"08:00 AM", "05:00 PM"}
	}
	var caretakerPtr *string
	if req.CaretakerID != "" {
		caretakerPtr = &req.CaretakerID
	} else if humanEmps, err := s.wfSvc.ListEmployees(ctx, "human", "active"); err == nil && len(humanEmps) > 0 {
		id := humanEmps[0].EmployeeID
		caretakerPtr = &id
	}
	return &workforce.CareSchedule{
		DietaryPlan:          dietary,
		FeedingTimes:         feedingTimes,
		EmergencyMedicalHold: false,
		CaretakerID:          caretakerPtr,
	}
}

func deriveUserCredentials(req OnboardingRequest) (string, string, string) {
	username := strings.ToLower(req.FirstName)
	if req.LastName != "" {
		username = strings.ToLower(fmt.Sprintf("%s.%s", req.FirstName, req.LastName))
	} else if req.Email != "" {
		parts := strings.Split(req.Email, "@")
		username = parts[0]
	}
	fullName := req.FirstName
	if req.LastName != "" {
		fullName = fmt.Sprintf("%s %s", req.FirstName, req.LastName)
	}
	email := req.Email
	if email == "" {
		email = fmt.Sprintf("%s@oci.local", username)
	}
	return username, fullName, email
}

func (s *OnboardingSaga) provisionITResources(ctx context.Context, req OnboardingRequest, employeeID, username, email, fullName string) (*VCSAccount, *Workspace, []AssetAllocation) {
	if req.EmployeeType == "feline" {
		return nil, nil, nil
	}

	var vcsAcc *VCSAccount
	var ws *Workspace
	var hwAssets []AssetAllocation
	var err error

	// 1. Provision VCS Account in Forgejo
	if s.vcsClient != nil {
		vcsAcc, err = s.vcsClient.ProvisionAccount(ctx, username, email, fullName, req.SSHKey)
		if err != nil {
			s.logger.Warn("VCS provisioning warning", "error", err)
		}
	}

	// 2. Provision Storage Workspace in Nextcloud
	if s.wsClient != nil {
		ws, err = s.wsClient.ProvisionWorkspace(ctx, username, email, req.Department, req.StorageQuota)
		if err != nil {
			s.logger.Warn("Workspace provisioning warning", "error", err)
		}
	}

	// 3. Allocate Initial Hardware in Snipe-IT
	if s.hwClient != nil {
		hwAssets, err = s.hwClient.AssignInitialHardware(ctx, HardwareAssignment{
			EmployeeID: employeeID,
			FirstName:  req.FirstName,
			LastName:   req.LastName,
			Email:      email,
			RoleTitle:  req.RoleTitle,
			Department: req.Department,
		})
		if err != nil {
			s.logger.Warn("Hardware asset allocation warning", "error", err)
		}
	}

	return vcsAcc, ws, hwAssets
}

func (s *OnboardingSaga) getChecklistTasks(ctx context.Context, req OnboardingRequest, employeeID string) []string {
	tasks, err := s.wfSvc.ListOnboardingChecklist(ctx, employeeID)
	if err != nil {
		s.logger.Warn("Failed to list onboarding checklist tasks", "error", err)
	}

	var taskNames []string
	for _, t := range tasks {
		taskNames = append(taskNames, t.TaskName)
	}

	// Enrich task list with COTS provisioning verification
	if req.EmployeeType != "feline" {
		hasVCS := false
		for _, name := range taskNames {
			if strings.Contains(name, "Forgejo") {
				hasVCS = true
				break
			}
		}
		if !hasVCS {
			taskNames = append(taskNames, "Forgejo Account Provisioning & SPIFFE ID Issuance")
		}
	}

	return taskNames
}

// publishWithRetry publishes a message with bounded retries instead of
// discarding failures; final failures are logged with topic and event ID
// only (never payload contents).
func publishWithRetry(logger *slog.Logger, pub message.Publisher, topic string, msg *message.Message) {
	var err error
	for attempt := 1; attempt <= 3; attempt++ {
		if err = pub.Publish(topic, msg); err == nil {
			return
		}
		if attempt < 3 {
			time.Sleep(time.Duration(attempt) * 100 * time.Millisecond)
		}
	}
	logger.Error("event publish failed after retries", "topic", topic, "event_id", msg.UUID, "error", err)
}

func (s *OnboardingSaga) publishOnboardingEvent(ctx context.Context, req OnboardingRequest, result *OnboardingResult) {
	if s.publisher == nil {
		return
	}
	// Publish the topic's producer contract (EmployeeOnboardedPayload) so
	// downstream notification handlers can resolve a verified recipient.
	// OnboardingResult is a domain aggregate with no contact fields, and
	// emitting it caused consumers to silently skip the notification.
	compliant := envelope.NewCompliantEventEnvelope(ctx, "events.workforce.employee_onboarded.v1", "", envelope.EmployeeOnboardedPayload{
		EmployeeID:   result.EmployeeID,
		EmployeeType: req.EmployeeType,
		FirstName:    req.FirstName,
		LastName:     req.LastName,
		Email:        req.Email,
		RoleTitle:    req.RoleTitle,
		Department:   req.Department,
	})
	event := EventEnvelope[envelope.EmployeeOnboardedPayload]{
		EventID:       compliant.EventID,
		EventType:     compliant.EventType,
		OccurredAt:    compliant.OccurredAt,
		CorrelationID: compliant.CorrelationID,
		Payload:       compliant.Payload,
	}
	data, _ := json.Marshal(event)
	msg := message.NewMessage(event.EventID, data)
	msg.SetContext(ctx)
	publishWithRetry(s.logger, s.publisher, "events.workforce.employee_onboarded.v1", msg)
}
