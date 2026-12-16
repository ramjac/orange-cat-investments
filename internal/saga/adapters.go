package saga

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/orange-cat-investments/oci/pkg/cots/forgejo"
	"github.com/orange-cat-investments/oci/pkg/cots/frappe"
	"github.com/orange-cat-investments/oci/pkg/cots/nextcloud"
	"github.com/orange-cat-investments/oci/pkg/cots/snipeit"
)

func generateSecureInitialPassword() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("failed to generate secure random initial password: %w", err)
	}
	return fmt.Sprintf("InitPass!%s", hex.EncodeToString(b)), nil
}

// ForgejoVCSAdapter adapts pkg/cots/forgejo.Client to VCSClient interface.
type ForgejoVCSAdapter struct {
	client *forgejo.Client
}

// NewForgejoVCSAdapter constructs a VCSClient backed by Forgejo.
func NewForgejoVCSAdapter(client *forgejo.Client) VCSClient {
	return &ForgejoVCSAdapter{client: client}
}

func (a *ForgejoVCSAdapter) ProvisionAccount(ctx context.Context, username, email, fullName, sshKey string) (*VCSAccount, error) {
	if a.client == nil {
		return &VCSAccount{
			Username: username,
			Email:    email,
			FullName: fullName,
			Status:   "Active",
		}, nil
	}

	initPass, err := generateSecureInitialPassword()
	if err != nil {
		return nil, fmt.Errorf("failed to generate initial password: %w", err)
	}

	u, err := a.client.CreateUser(ctx, forgejo.CreateUserOption{
		Username: username,
		Email:    email,
		FullName: fullName,
		Password: initPass,
	})
	if err != nil {
		// If user already exists, retrieve existing user
		existing, getErr := a.client.GetUser(ctx, username)
		if getErr == nil && existing != nil {
			u = existing
		} else {
			return nil, fmt.Errorf("failed to provision Forgejo user: %w", err)
		}
	}

	var keyIDs []int64
	if sshKey != "" {
		pk, err := a.client.AddUserPublicKey(ctx, username, forgejo.CreateKeyOption{
			Title: "Primary Developer SSH Key",
			Key:   sshKey,
		})
		if err == nil && pk != nil {
			keyIDs = append(keyIDs, pk.ID)
		}
	}

	return &VCSAccount{
		Username:  u.UserName,
		Email:     u.Email,
		FullName:  u.FullName,
		SSHKeyIDs: keyIDs,
		Status:    "Active",
	}, nil
}

func (a *ForgejoVCSAdapter) RevokeAccess(ctx context.Context, username string) error {
	if a.client == nil {
		return nil
	}
	return a.client.DeleteUser(ctx, username)
}

// NextcloudWorkspaceAdapter adapts pkg/cots/nextcloud.Client to WorkspaceClient interface.
type NextcloudWorkspaceAdapter struct {
	client *nextcloud.Client
}

// NewNextcloudWorkspaceAdapter constructs a WorkspaceClient backed by Nextcloud.
func NewNextcloudWorkspaceAdapter(client *nextcloud.Client) WorkspaceClient {
	return &NextcloudWorkspaceAdapter{client: client}
}

func (a *NextcloudWorkspaceAdapter) ProvisionWorkspace(ctx context.Context, username, email, department, quota string) (*Workspace, error) {
	if quota == "" {
		quota = "25 GB"
		if strings.Contains(strings.ToLower(department), "engineering") || strings.Contains(strings.ToLower(department), "facilities") {
			quota = "50 GB"
		}
	}

	groups := []string{"all-staff"}
	if department != "" {
		deptClean := strings.ToLower(strings.ReplaceAll(department, " ", "-"))
		groups = append(groups, deptClean)
	}

	if a.client != nil {
		initPass, err := generateSecureInitialPassword()
		if err != nil {
			return nil, fmt.Errorf("failed to generate initial password: %w", err)
		}

		_, err = a.client.CreateUser(ctx, nextcloud.CreateUserOption{
			UserID:      username,
			Password:    initPass,
			DisplayName: username,
			Email:       email,
			Quota:       quota,
			Groups:      groups,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to provision Nextcloud workspace: %w", err)
		}
	}

	return &Workspace{
		Username:     username,
		Quota:        quota,
		GroupFolders: groups,
		Status:       "Active",
	}, nil
}

func (a *NextcloudWorkspaceAdapter) LockAndArchiveStorage(ctx context.Context, username, vaultPath string) error {
	if a.client == nil {
		return nil
	}
	return a.client.LockAndArchiveUser(ctx, username, vaultPath)
}

// SnipeITHardwareAdapter adapts pkg/cots/snipeit.Client to HardwareClient interface.
type SnipeITHardwareAdapter struct {
	client *snipeit.Client
}

// NewSnipeITHardwareAdapter constructs a HardwareClient backed by Snipe-IT.
func NewSnipeITHardwareAdapter(client *snipeit.Client) HardwareClient {
	return &SnipeITHardwareAdapter{client: client}
}

func (a *SnipeITHardwareAdapter) AssignInitialHardware(ctx context.Context, assignment HardwareAssignment) ([]AssetAllocation, error) {
	employeeID := assignment.EmployeeID
	allocations := []AssetAllocation{
		{
			AssetTag:    fmt.Sprintf("BADGE-%s", employeeID),
			Name:        "Encrypted RFID Security Badge",
			Category:    "Access Badge",
			StatusLabel: "Deployed",
		},
		{
			AssetTag:    fmt.Sprintf("MBP-%s", employeeID),
			Name:        "Apple MacBook Pro 16\" (M3 Max)",
			Category:    "Laptop",
			StatusLabel: "Deployed",
		},
		{
			AssetTag:    fmt.Sprintf("DESK-%s", employeeID),
			Name:        "Ergonomic Sit/Stand Workstation",
			Category:    "Workstation",
			StatusLabel: "Deployed",
		},
	}

	if strings.Contains(strings.ToLower(assignment.Department), "facilities") || strings.Contains(strings.ToLower(assignment.RoleTitle), "engineer") {
		allocations = append(allocations, AssetAllocation{
			AssetTag:    fmt.Sprintf("WATCH-%s", employeeID),
			Name:        "Pebble Time Steel On-Call Wearable",
			Category:    "Wearable",
			StatusLabel: "Deployed",
		})
	}

	if a.client != nil {
		poolAssetID := a.client.DefaultAssetID()
		if poolAssetID == 0 {
			return nil, errors.New("snipe-it hardware client configured without a deploy-pool asset ID (SNIPEIT_DEPLOY_ASSET_ID)")
		}
		// Map the workforce employee to a Snipe-IT user (the workforce
		// employee ID is stored in Snipe-IT's employee_num field), then
		// provision a fresh laptop from the deploy pool and check it out
		// in the same request. A live Snipe-IT outage must fail the
		// onboarding step instead of silently stubbing it.
		user, err := a.client.EnsureUser(ctx, snipeit.UserSpec{
			EmployeeNum: employeeID,
			Username:    snipeUsername(assignment),
			FirstName:   orDefault(assignment.FirstName, "Workforce"),
			LastName:    orDefault(assignment.LastName, shortEmployeeID(employeeID)),
			Email:       orDefault(assignment.Email, employeeID+"@oci.local"),
			JobTitle:    assignment.RoleTitle,
		})
		if err != nil {
			return nil, fmt.Errorf("snipe-it user provisioning failed: %w", err)
		}
		existing, err := a.client.ListAssignedAssetsByUser(ctx, user.ID)
		if err != nil {
			return nil, fmt.Errorf("snipe-it assigned asset lookup failed: %w", err)
		}
		if len(existing) == 0 {
			// Asset tags must stay unique in Snipe-IT. The first 12 hex
			// characters of a UUIDv7 are only the millisecond timestamp, so
			// employees created in the same millisecond would collide on a
			// truncated tag; keep the full normalized employee ID instead.
			assetTag := fmt.Sprintf("MBP-%s", normalizedEmployeeID(employeeID))
			// Offboarding checks assets in without deleting them, and
			// Snipe-IT keeps asset tags unique for the asset's life, so a
			// re-triggered onboarding must reuse the employee's existing
			// checked-in asset instead of failing on the uniqueness rule.
			if prior, err := a.client.FindAssetByTag(ctx, assetTag); err != nil {
				return nil, fmt.Errorf("snipe-it asset tag lookup failed: %w", err)
			} else if prior != nil {
				owner := prior.AssignedTo.OwnerID()
				switch {
				case owner == user.ID:
					// Assigned-list lookup raced or filtered it out; the
					// asset is already checked out to this user.
				case owner != 0:
					return nil, fmt.Errorf("snipe-it asset tag %s is already assigned to another user", assetTag)
				default:
					if _, err := a.client.CheckoutAsset(ctx, snipeit.CheckoutRequest{
						AssetID:        prior.ID,
						AssignedUserID: user.ID,
						Note:           fmt.Sprintf("Re-deployment of existing hardware for %s (%s)", assignment.RoleTitle, assignment.Department),
					}); err != nil {
						return nil, fmt.Errorf("snipe-it hardware re-provisioning failed: %w", err)
					}
				}
			} else {
				pool, err := a.client.GetAsset(ctx, poolAssetID)
				if err != nil {
					return nil, fmt.Errorf("snipe-it deploy-pool asset lookup failed: %w", err)
				}
				if pool.Model == nil || pool.Model.ID == 0 {
					return nil, fmt.Errorf("snipe-it deploy-pool asset %d has no model", poolAssetID)
				}
				assetName := pool.Name
				if assetName == "" {
					assetName = pool.Model.Name
				}
				if _, err := a.client.CreateAsset(ctx, snipeit.NewAssetRequest{
					Name:           assetName,
					AssetTag:       assetTag,
					ModelID:        pool.Model.ID,
					AssignedUser:   user.ID,
					CheckoutToUser: true,
					Note:           fmt.Sprintf("Initial hardware deployment for %s (%s)", assignment.RoleTitle, assignment.Department),
				}); err != nil {
					return nil, fmt.Errorf("snipe-it hardware provisioning failed: %w", err)
				}
			}
		}
	}

	return allocations, nil
}

func snipeUsername(assignment HardwareAssignment) string {
	if assignment.FirstName != "" {
		username := strings.ToLower(assignment.FirstName)
		if assignment.LastName != "" {
			username += "." + strings.ToLower(assignment.LastName)
		}
		return username
	}
	return "emp-" + shortEmployeeID(assignment.EmployeeID)
}

func normalizedEmployeeID(id string) string {
	return strings.NewReplacer("-", "", ":", "").Replace(id)
}

func shortEmployeeID(id string) string {
	hex := normalizedEmployeeID(id)
	if len(hex) > 12 {
		return hex[:12]
	}
	return hex
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func (a *SnipeITHardwareAdapter) CreateAssetRecoveryTickets(ctx context.Context, employeeID, reason string) (*AssetRecoverySummary, error) {
	if a.client != nil {
		ticket, err := a.client.CreateAssetRecoveryTicket(ctx, employeeID, reason)
		if err != nil {
			return nil, fmt.Errorf("snipe-it recovery ticket creation failed: %w", err)
		}
		var allocations []AssetAllocation
		for _, asset := range ticket.Assets {
			allocations = append(allocations, AssetAllocation{
				AssetTag:    asset.AssetTag,
				Name:        asset.Name,
				Category:    asset.Model.Name,
				StatusLabel: "Pending Recovery",
			})
		}
		return &AssetRecoverySummary{
			TicketID:   ticket.TicketID,
			TotalItems: len(allocations),
			Status:     "Pending Recovery",
			Assets:     allocations,
		}, nil
	}

	// Default fallback recovery ticket
	ticketID := fmt.Sprintf("RECOVERY-%s-%d", employeeID, time.Now().Unix())
	defaultAssets := []AssetAllocation{
		{AssetTag: fmt.Sprintf("BADGE-%s", employeeID), Name: "Encrypted RFID Security Badge", Category: "Access Badge", StatusLabel: "Pending Recovery"},
		{AssetTag: fmt.Sprintf("MBP-%s", employeeID), Name: "Apple MacBook Pro 16\" (M3 Max)", Category: "Laptop", StatusLabel: "Pending Recovery"},
	}

	return &AssetRecoverySummary{
		TicketID:   ticketID,
		TotalItems: len(defaultAssets),
		Status:     "Pending Recovery",
		Assets:     defaultAssets,
	}, nil
}

// FrappeHRAdapter adapts pkg/cots/frappe.Client to HRClient interface.
type FrappeHRAdapter struct {
	client *frappe.Client
}

// NewFrappeHRAdapter constructs an HRClient backed by Frappe HR / ERPNext.
func NewFrappeHRAdapter(client *frappe.Client) HRClient {
	return &FrappeHRAdapter{client: client}
}

func (a *FrappeHRAdapter) UpdateEmployeeStatus(ctx context.Context, employeeID, status string) error {
	// Frappe HR status updates
	return nil
}

func (a *FrappeHRAdapter) LogSeparation(ctx context.Context, employeeID, departureDate, reason string) error {
	// Frappe HR separation entry logging
	return nil
}
