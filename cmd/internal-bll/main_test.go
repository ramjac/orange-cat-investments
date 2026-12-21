package main

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/orange-cat-investments/oci/internal/app/internalbll"
	facilitiesv1 "github.com/orange-cat-investments/oci/pkg/gen/go/facilities/v1"
	internalbllv1 "github.com/orange-cat-investments/oci/pkg/gen/go/internal_bll/v1"
	opsv1 "github.com/orange-cat-investments/oci/pkg/gen/go/ops/v1"
	workforcev1 "github.com/orange-cat-investments/oci/pkg/gen/go/workforce/v1"
	"github.com/orange-cat-investments/oci/pkg/grpcutil"
)

type mockPub struct {
	mu     sync.Mutex
	topics []string
}

func (m *mockPub) Publish(topic string, _ any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.topics = append(m.topics, topic)
	return nil
}

type mockWFClient struct {
	workforcev1.WorkforceServiceClient
}

func (m *mockWFClient) CreateIncident(_ context.Context, in *workforcev1.CreateIncidentRequest) (*workforcev1.CreateIncidentResponse, error) {
	return &workforcev1.CreateIncidentResponse{
		Incident: &workforcev1.WorkplaceIncident{
			IncidentID:  "inc-test-001",
			Title:       in.Title,
			Category:    in.Category,
			Severity:    in.Severity,
			Status:      "open",
			Description: in.Description,
		},
	}, nil
}

func (m *mockWFClient) OnboardEmployee(_ context.Context, in *workforcev1.OnboardEmployeeRequest) (*workforcev1.OnboardEmployeeResponse, error) {
	return &workforcev1.OnboardEmployeeResponse{
		Employee: &workforcev1.Employee{
			EmployeeID:   "emp-test-001",
			EmployeeType: in.Employee.EmployeeType,
			FirstName:    in.Employee.FirstName,
			RoleTitle:    in.Employee.RoleTitle,
			Department:   in.Employee.Department,
			Status:       "onboarding",
		},
	}, nil
}

func (m *mockWFClient) UpdateEmployeeStatus(_ context.Context, in *workforcev1.UpdateEmployeeStatusRequest) (*workforcev1.UpdateEmployeeStatusResponse, error) {
	return &workforcev1.UpdateEmployeeStatusResponse{
		Employee: &workforcev1.Employee{
			EmployeeID: in.EmployeeID,
			Status:     in.Status,
		},
	}, nil
}

func (m *mockWFClient) ListOnboardingChecklist(_ context.Context, _ *workforcev1.ListOnboardingChecklistRequest) (*workforcev1.ListOnboardingChecklistResponse, error) {
	return &workforcev1.ListOnboardingChecklistResponse{}, nil
}

func (m *mockWFClient) GetCareSchedule(_ context.Context, _ *workforcev1.GetCareScheduleRequest) (*workforcev1.GetCareScheduleResponse, error) {
	return &workforcev1.GetCareScheduleResponse{}, nil
}

func (m *mockWFClient) GetEmployee(_ context.Context, in *workforcev1.GetEmployeeRequest) (*workforcev1.GetEmployeeResponse, error) {
	return &workforcev1.GetEmployeeResponse{
		Employee: &workforcev1.Employee{
			EmployeeID: in.EmployeeID,
			FirstName:  "Alice",
			Status:     "onboarding",
		},
	}, nil
}

type mockFacClient struct {
	facilitiesv1.FacilitiesServiceClient
}

func (m *mockFacClient) CreateOTAJob(_ context.Context, in *facilitiesv1.CreateOTAJobRequest) (*facilitiesv1.CreateOTAJobResponse, error) {
	var jobs []*facilitiesv1.DeviceOTAJob
	for _, aid := range in.AssetIDs {
		jobs = append(jobs, &facilitiesv1.DeviceOTAJob{
			JobID:     "ota-job-001",
			AssetID:   aid,
			ReleaseID: in.ReleaseID,
			Status:    "queued",
		})
	}
	return &facilitiesv1.CreateOTAJobResponse{Jobs: jobs}, nil
}

func (m *mockFacClient) ListFirmwareReleases(_ context.Context, _ *facilitiesv1.ListFirmwareReleasesRequest) (*facilitiesv1.ListFirmwareReleasesResponse, error) {
	return &facilitiesv1.ListFirmwareReleasesResponse{
		Releases: []*facilitiesv1.FirmwareRelease{
			{
				ReleaseID:       "rel-v2.1",
				DeviceType:      "edge_camera",
				Version:         "2.1.0",
				FileURL:         "http://forgejo-service.oci-internal.svc.cluster.local:3000/api/packages/oci/generic/edge-firmware/2.1.0/edge_camera.bin",
				Checksum:        "abc123",
				CosignSignature: "sig-test",
			},
		},
	}, nil
}

type mockOpsClient struct {
	opsv1.OpsServiceClient
}

func (m *mockOpsClient) AppendAuditLog(_ context.Context, _ *opsv1.AppendAuditLogRequest) (*opsv1.AppendAuditLogResponse, error) {
	return &opsv1.AppendAuditLogResponse{}, nil
}

func (m *mockOpsClient) CreateTicket(_ context.Context, in *opsv1.CreateTicketRequest) (*opsv1.CreateTicketResponse, error) {
	return &opsv1.CreateTicketResponse{
		Ticket: &opsv1.ITTicket{
			TicketID: "tkt-pebble-001",
			Title:    in.Title,
			Severity: in.Severity,
			IsUrgent: in.IsUrgent,
		},
	}, nil
}

func TestInternalBLLCreateIncidentAndOTA(t *testing.T) {
	pub := &mockPub{}
	srv := internalbll.NewServer(&mockWFClient{}, &mockFacClient{}, &mockOpsClient{}, pub, nil)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	grpcSrv := grpcutil.NewServer(nil)
	internalbllv1.RegisterInternalBLLServiceServer(grpcSrv, srv)
	go func() { _ = grpcSrv.Serve(lis) }()
	defer grpcSrv.Stop()

	conn, err := grpcutil.Dial(context.Background(), lis.Addr().String(), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	client := internalbllv1.NewInternalBLLServiceClient(conn)

	adminCtx := grpcutil.WithOutgoingActor(context.Background(), grpcutil.ActorContext{ActorID: "emp-admin-01", Role: "admin"})
	// 1. Create incident & verify event publication
	incResp, err := client.CreateIncident(adminCtx, &workforcev1.CreateIncidentRequest{
		Title:       "Unauthorized Perch",
		Category:    "perch_dispute",
		Severity:    "high",
		Description: "Biscuit climbed server rack",
	})
	if err != nil {
		t.Fatalf("CreateIncident: %v", err)
	}
	if incResp.Incident == nil || incResp.Incident.IncidentID != "inc-test-001" {
		t.Fatalf("unexpected incident response: %+v", incResp)
	}

	// 2. Trigger OTA rollout & verify event publication
	otaResp, err := client.TriggerOTARollout(adminCtx, &facilitiesv1.CreateOTAJobRequest{
		AssetIDs:  []string{"asset-001", "asset-002"},
		ReleaseID: "rel-v2.1",
	})
	if err != nil {
		t.Fatalf("TriggerOTARollout: %v", err)
	}
	if len(otaResp.Jobs) != 2 {
		t.Fatalf("expected 2 OTA jobs, got %d", len(otaResp.Jobs))
	}

	// 3. Onboard employee via saga & verify event publication
	onboardResp, err := client.OnboardEmployee(context.Background(), &internalbllv1.OnboardEmployeeSagaRequest{
		EmployeeType: "human",
		FirstName:    "Alice",
		RoleTitle:    "Engineer",
		Department:   "IT",
	})
	if err != nil {
		t.Fatalf("OnboardEmployee: %v", err)
	}
	if onboardResp.Employee == nil || onboardResp.Employee.EmployeeID != "emp-test-001" {
		t.Fatalf("unexpected onboard response: %+v", onboardResp)
	}

	// 4. Broadcast Pebble alert via Ops
	pebbleResp, err := client.BroadcastPebbleIncidentAlert(context.Background(), &internalbllv1.BroadcastPebbleIncidentAlertRequest{
		IncidentID:  "inc-test-001",
		Title:       "Unauthorized Perch",
		Category:    "unauthorized_perch",
		Severity:    "high",
		Description: "Biscuit climbed server rack",
	})
	if err != nil {
		t.Fatalf("BroadcastPebbleIncidentAlert: %v", err)
	}
	if pebbleResp.TicketID != "tkt-pebble-001" {
		t.Fatalf("unexpected pebble ticket_id: %s", pebbleResp.TicketID)
	}

	pub.mu.Lock()
	topicCount := len(pub.topics)
	pub.mu.Unlock()
	if topicCount != 0 {
		t.Fatalf("expected 0 direct broker publishes when domain APIs persist outbox events atomically, got %d", topicCount)
	}
}

func TestInitWorkspaceClient(t *testing.T) {
	t.Run("returns nil when env vars unset", func(t *testing.T) {
		t.Setenv("NEXTCLOUD_URL", "")
		t.Setenv("NEXTCLOUD_ADMIN_USER", "")
		t.Setenv("NEXTCLOUD_ADMIN_PASS", "")
		t.Setenv("NEXTCLOUD_ADMIN_PASSWORD", "")

		var buf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&buf, nil))
		ws := initWorkspaceClient(logger)
		if ws != nil {
			t.Fatalf("expected nil WorkspaceClient when env vars are unset, got %T", ws)
		}
		if buf.Len() != 0 {
			t.Fatalf("expected no initialization log when unset, got: %s", buf.String())
		}
	})

	t.Run("initializes WorkspaceClient and logs without leaking password", func(t *testing.T) {
		t.Setenv("NEXTCLOUD_URL", "http://nextcloud-service.oci-internal.svc.cluster.local:80")
		t.Setenv("NEXTCLOUD_ADMIN_USER", "admin")
		t.Setenv("NEXTCLOUD_ADMIN_PASS", "super-secret-nextcloud-pass")

		var buf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&buf, nil))
		ws := initWorkspaceClient(logger)
		if ws == nil {
			t.Fatal("expected non-nil WorkspaceClient when NEXTCLOUD_URL and NEXTCLOUD_ADMIN_USER are set")
		}
		logged := buf.String()
		if !strings.Contains(logged, "initialized Nextcloud COTS workspace client") {
			t.Fatalf("expected initialization log entry, got: %s", logged)
		}
		if strings.Contains(logged, "super-secret-nextcloud-pass") {
			t.Fatalf("CWE-532 violation: password leaked in log output: %s", logged)
		}
	})
}
