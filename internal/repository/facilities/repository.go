package facilities

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/orange-cat-investments/oci/pkg/dbpool"
	"github.com/orange-cat-investments/oci/pkg/outbox"
)

// DefaultHeartbeatStaleSeconds is 3x the 60s heartbeat interval (180s).
const DefaultHeartbeatStaleSeconds int32 = 180

var ErrAssetNotFound = errors.New("hardware asset not found")

type AssetConnectivity struct {
	Asset  *HardwareAsset `json:"asset"`
	Online bool           `json:"online"`
}

// IsAssetOnline derives device connectivity at read time from last_ping_at.
func IsAssetOnline(lastPingAt *time.Time, now time.Time, staleAfterSeconds int32) bool {
	if lastPingAt == nil {
		return false
	}
	if staleAfterSeconds <= 0 {
		staleAfterSeconds = DefaultHeartbeatStaleSeconds
	}
	cutoff := now.Add(-time.Duration(staleAfterSeconds) * time.Second)
	return !lastPingAt.Before(cutoff)
}

type HardwareAsset struct {
	AssetID            string     `json:"asset_id"`
	SerialNumber       string     `json:"serial_number"`
	AssetType          string     `json:"asset_type"`
	Model              string     `json:"model"`
	Status             string     `json:"status"`
	ZoneID             *string    `json:"zone_id,omitempty"`
	AssignedEmployeeID *string    `json:"assigned_employee_id,omitempty"`
	LastPingAt         *time.Time `json:"last_ping_at,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

type MaintenanceTicket struct {
	TicketID             string     `json:"ticket_id"`
	AssetID              string     `json:"asset_id"`
	Title                string     `json:"title"`
	Description          string     `json:"description"`
	Priority             string     `json:"priority"`
	Status               string     `json:"status"`
	AssignedTechnicianID *string    `json:"assigned_technician_id,omitempty"`
	ReportedBy           *string    `json:"reported_by,omitempty"`
	ResolvedAt           *time.Time `json:"resolved_at,omitempty"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            time.Time  `json:"updated_at"`
}

type MaintenanceLog struct {
	LogID         string    `json:"log_id"`
	TicketID      *string   `json:"ticket_id,omitempty"`
	AssetID       string    `json:"asset_id"`
	TechnicianID  *string   `json:"technician_id,omitempty"`
	QRCodeScanned string    `json:"qr_code_scanned"`
	ActionTaken   string    `json:"action_taken"`
	Notes         *string   `json:"notes,omitempty"`
	SyncedAt      time.Time `json:"synced_at"`
	CreatedAt     time.Time `json:"created_at"`
}

type FirmwareRelease struct {
	ReleaseID          string    `json:"release_id"`
	DeviceType         string    `json:"device_type"`
	Version            string    `json:"version"`
	FileURL            string    `json:"file_url"`
	Checksum           string    `json:"checksum"`
	CosignSignature    string    `json:"cosign_signature"`
	MinHardwareVersion *string   `json:"min_hardware_version,omitempty"`
	Status             string    `json:"status"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

type DeviceOTAJob struct {
	JobID        string     `json:"job_id"`
	AssetID      string     `json:"asset_id"`
	ReleaseID    string     `json:"release_id"`
	Status       string     `json:"status"`
	ErrorMessage *string    `json:"error_message,omitempty"`
	ScheduledAt  time.Time  `json:"scheduled_at"`
	CompletedAt  *time.Time `json:"completed_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

type EnvironmentalTelemetry struct {
	TelemetryID         string    `json:"telemetry_id"`
	ZoneID              string    `json:"zone_id"`
	TemperatureC        float64   `json:"temperature_c"`
	RelativeHumidityPct float64   `json:"relative_humidity_pct"`
	LightIntensityLux   float64   `json:"light_intensity_lux"`
	NoiseLevelDB        float64   `json:"noise_level_db"`
	RecordedAt          time.Time `json:"recorded_at"`
}

type Repository interface {
	GetAssetByID(ctx context.Context, assetID string) (*HardwareAsset, error)
	ListAssets(ctx context.Context, limit int32, cursorCreatedAt *time.Time, cursorID *string, assetType ...*string) ([]*HardwareAsset, error)
	CreateAsset(ctx context.Context, asset *HardwareAsset) (*HardwareAsset, error)
	RecordAssetHeartbeat(ctx context.Context, serialNumber string, observedAt time.Time) (*HardwareAsset, error)
	ListAssetConnectivity(ctx context.Context, zoneID *string, staleAfterSeconds int32) ([]*AssetConnectivity, error)
	CreateMaintenanceTicket(ctx context.Context, ticket *MaintenanceTicket) (*MaintenanceTicket, error)
	BatchInsertMaintenanceLogs(ctx context.Context, logs []*MaintenanceLog) ([]*MaintenanceLog, error)
	ListMaintenanceLogsByAsset(ctx context.Context, assetID string) ([]*MaintenanceLog, error)
	CreateFirmwareRelease(ctx context.Context, release *FirmwareRelease) (*FirmwareRelease, error)
	ListFirmwareReleases(ctx context.Context, deviceType string) ([]*FirmwareRelease, error)
	CreateOTAJob(ctx context.Context, job *DeviceOTAJob) (*DeviceOTAJob, error)
	BatchCreateOTAJobs(ctx context.Context, jobs []*DeviceOTAJob) ([]*DeviceOTAJob, error)
	UpdateOTAJobStatus(ctx context.Context, jobID string, status string, errorMsg *string, completedAt *time.Time) (*DeviceOTAJob, error)
	ListOTAJobsByAsset(ctx context.Context, assetID string) ([]*DeviceOTAJob, error)
	RecordEnvironmentalTelemetry(ctx context.Context, t *EnvironmentalTelemetry) (*EnvironmentalTelemetry, error)
	GetLatestEnvironmentalTelemetry(ctx context.Context, zoneID string, limit int) ([]*EnvironmentalTelemetry, error)
	ClaimOutboxEvents(ctx context.Context, limit int32, lease time.Duration) ([]*outbox.Record, error)
	AckOutboxEvents(ctx context.Context, publishedIDs []int64, failures []outbox.Failure) (int, error)
}

type pgxRepository struct {
	db dbpool.Executor
}

// NewRepository returns a PostgreSQL-backed facilities.Repository. Callers
// should pass a dbpool.WithLogging-wrapped executor so pgxpool and PgBouncer
// failures emit structured diagnostics (Phase 12 / 7.51).
func NewRepository(db dbpool.Executor) Repository {
	return &pgxRepository{db: db}
}

func (r *pgxRepository) GetAssetByID(ctx context.Context, assetID string) (*HardwareAsset, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	var a HardwareAsset
	query := `SELECT asset_id, serial_number, asset_type, model, status, zone_id, assigned_employee_id, last_ping_at, created_at, updated_at
              FROM facilities.hardware_assets WHERE asset_id = $1`
	err := r.db.QueryRow(ctx, query, assetID).Scan(
		&a.AssetID,
		&a.SerialNumber,
		&a.AssetType,
		&a.Model,
		&a.Status,
		&a.ZoneID,
		&a.AssignedEmployeeID,
		&a.LastPingAt,
		&a.CreatedAt,
		&a.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (r *pgxRepository) ListAssets(ctx context.Context, limit int32, cursorCreatedAt *time.Time, cursorID *string, assetType ...*string) ([]*HardwareAsset, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	var filterAssetType *string
	if len(assetType) > 0 {
		filterAssetType = assetType[0]
	}
	query := `SELECT asset_id, serial_number, asset_type, model, status, zone_id, assigned_employee_id, last_ping_at, created_at, updated_at
              FROM facilities.hardware_assets
              WHERE ($1::timestamptz IS NULL OR $2::uuid IS NULL OR (created_at, asset_id) < ($1, $2))
                AND ($4::text IS NULL OR $4::text = '' OR asset_type = $4)
              ORDER BY created_at DESC, asset_id DESC
              LIMIT $3`
	rows, err := r.db.Query(ctx, query, cursorCreatedAt, cursorID, limit, filterAssetType)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var assets []*HardwareAsset
	for rows.Next() {
		var a HardwareAsset
		if err := rows.Scan(&a.AssetID, &a.SerialNumber, &a.AssetType, &a.Model, &a.Status, &a.ZoneID, &a.AssignedEmployeeID, &a.LastPingAt, &a.CreatedAt, &a.UpdatedAt); err != nil {
			return nil, err
		}
		assets = append(assets, &a)
	}
	return assets, rows.Err()
}

func (r *pgxRepository) CreateAsset(ctx context.Context, asset *HardwareAsset) (*HardwareAsset, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	query := `INSERT INTO facilities.hardware_assets (
                  serial_number, asset_type, model, status, zone_id
              ) VALUES ($1, $2, $3, $4, $5)
              RETURNING asset_id, serial_number, asset_type, model, status, zone_id, assigned_employee_id, last_ping_at, created_at, updated_at`
	var a HardwareAsset
	err := r.db.QueryRow(ctx, query, asset.SerialNumber, asset.AssetType, asset.Model, asset.Status, asset.ZoneID).
		Scan(
			&a.AssetID,
			&a.SerialNumber,
			&a.AssetType,
			&a.Model,
			&a.Status,
			&a.ZoneID,
			&a.AssignedEmployeeID,
			&a.LastPingAt,
			&a.CreatedAt,
			&a.UpdatedAt,
		)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (r *pgxRepository) RecordAssetHeartbeat(ctx context.Context, serialNumber string, observedAt time.Time) (*HardwareAsset, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	if observedAt.IsZero() {
		observedAt = time.Now().UTC()
	}
	var a HardwareAsset
	query := `UPDATE facilities.hardware_assets
              SET last_ping_at = $2, updated_at = CURRENT_TIMESTAMP
              WHERE serial_number = $1
              RETURNING asset_id, serial_number, asset_type, model, status, zone_id, assigned_employee_id, last_ping_at, created_at, updated_at`
	err := r.db.QueryRow(ctx, query, serialNumber, observedAt).Scan(
		&a.AssetID,
		&a.SerialNumber,
		&a.AssetType,
		&a.Model,
		&a.Status,
		&a.ZoneID,
		&a.AssignedEmployeeID,
		&a.LastPingAt,
		&a.CreatedAt,
		&a.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrAssetNotFound
		}
		return nil, err
	}
	return &a, nil
}

func (r *pgxRepository) ListAssetConnectivity(ctx context.Context, zoneID *string, staleAfterSeconds int32) ([]*AssetConnectivity, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	if staleAfterSeconds <= 0 {
		staleAfterSeconds = DefaultHeartbeatStaleSeconds
	}
	var filterZone *string
	if zoneID != nil && *zoneID != "" {
		filterZone = zoneID
	}
	query := `SELECT asset_id, serial_number, asset_type, model, status, zone_id, assigned_employee_id, last_ping_at, created_at, updated_at,
                     (last_ping_at IS NOT NULL AND last_ping_at >= CURRENT_TIMESTAMP - ($2 * INTERVAL '1 second')) AS online
              FROM facilities.hardware_assets
              WHERE ($1::uuid IS NULL OR zone_id = $1)
              ORDER BY created_at DESC, asset_id DESC`
	rows, err := r.db.Query(ctx, query, filterZone, staleAfterSeconds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []*AssetConnectivity
	for rows.Next() {
		var a HardwareAsset
		var online bool
		if err := rows.Scan(
			&a.AssetID,
			&a.SerialNumber,
			&a.AssetType,
			&a.Model,
			&a.Status,
			&a.ZoneID,
			&a.AssignedEmployeeID,
			&a.LastPingAt,
			&a.CreatedAt,
			&a.UpdatedAt,
			&online,
		); err != nil {
			return nil, err
		}
		result = append(result, &AssetConnectivity{
			Asset:  &a,
			Online: online,
		})
	}
	return result, rows.Err()
}

func (r *pgxRepository) CreateMaintenanceTicket(ctx context.Context, ticket *MaintenanceTicket) (*MaintenanceTicket, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	query := `INSERT INTO facilities.maintenance_tickets (
                  asset_id, title, description, priority, status
              ) VALUES ($1, $2, $3, $4, 'open')
              RETURNING ticket_id, asset_id, title, description, priority, status, assigned_technician_id, reported_by, resolved_at, created_at, updated_at`
	var t MaintenanceTicket
	err := r.db.QueryRow(ctx, query, ticket.AssetID, ticket.Title, ticket.Description, ticket.Priority).
		Scan(
			&t.TicketID,
			&t.AssetID,
			&t.Title,
			&t.Description,
			&t.Priority,
			&t.Status,
			&t.AssignedTechnicianID,
			&t.ReportedBy,
			&t.ResolvedAt,
			&t.CreatedAt,
			&t.UpdatedAt,
		)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (r *pgxRepository) BatchInsertMaintenanceLogs(ctx context.Context, logs []*MaintenanceLog) ([]*MaintenanceLog, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	if len(logs) == 0 {
		return []*MaintenanceLog{}, nil
	}

	n := len(logs)
	ticketIDs := make([]*string, n)
	assetIDs := make([]string, n)
	technicianIDs := make([]*string, n)
	qrCodes := make([]string, n)
	actions := make([]string, n)
	notes := make([]*string, n)
	createdAts := make([]time.Time, n)

	for i, l := range logs {
		ticketIDs[i] = l.TicketID
		assetIDs[i] = l.AssetID
		technicianIDs[i] = l.TechnicianID
		qrCodes[i] = l.QRCodeScanned
		actions[i] = l.ActionTaken
		notes[i] = l.Notes
		if l.CreatedAt.IsZero() {
			createdAts[i] = time.Now().UTC()
		} else {
			createdAts[i] = l.CreatedAt
		}
	}

	query := `INSERT INTO facilities.maintenance_logs (
		ticket_id, asset_id, technician_id, qr_code_scanned, action_taken, notes, created_at
	) SELECT * FROM UNNEST(
		$1::uuid[], $2::uuid[], $3::uuid[], $4::text[], $5::text[], $6::text[], $7::timestamptz[]
	) RETURNING log_id, ticket_id, asset_id, technician_id, qr_code_scanned, action_taken, notes, synced_at, created_at`

	rows, err := r.db.Query(ctx, query, ticketIDs, assetIDs, technicianIDs, qrCodes, actions, notes, createdAts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make([]*MaintenanceLog, 0, n)
	for rows.Next() {
		var l MaintenanceLog
		if err := rows.Scan(
			&l.LogID,
			&l.TicketID,
			&l.AssetID,
			&l.TechnicianID,
			&l.QRCodeScanned,
			&l.ActionTaken,
			&l.Notes,
			&l.SyncedAt,
			&l.CreatedAt,
		); err != nil {
			return nil, err
		}
		result = append(result, &l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return result, nil
}

func (r *pgxRepository) ListMaintenanceLogsByAsset(ctx context.Context, assetID string) ([]*MaintenanceLog, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}

	query := `SELECT log_id, ticket_id, asset_id, technician_id, qr_code_scanned, action_taken, notes, synced_at, created_at FROM facilities.maintenance_logs WHERE asset_id = $1 ORDER BY created_at DESC`
	rows, err := r.db.Query(ctx, query, assetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []*MaintenanceLog
	for rows.Next() {
		var l MaintenanceLog
		if err := rows.Scan(&l.LogID, &l.TicketID, &l.AssetID, &l.TechnicianID, &l.QRCodeScanned, &l.ActionTaken, &l.Notes, &l.SyncedAt, &l.CreatedAt); err != nil {
			return nil, err
		}
		list = append(list, &l)
	}
	return list, rows.Err()
}

func (r *pgxRepository) RecordEnvironmentalTelemetry(ctx context.Context, t *EnvironmentalTelemetry) (*EnvironmentalTelemetry, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	query := `INSERT INTO facilities.environmental_telemetry (zone_id, temperature_c, relative_humidity_pct, light_intensity_lux, noise_level_db, recorded_at)
	          VALUES ($1, $2, $3, $4, $5, COALESCE($6, CURRENT_TIMESTAMP))
	          RETURNING telemetry_id, recorded_at`
	var recordedAt time.Time
	if t.RecordedAt.IsZero() {
		recordedAt = time.Now().UTC()
	} else {
		recordedAt = t.RecordedAt
	}
	err := r.db.QueryRow(ctx, query, t.ZoneID, t.TemperatureC, t.RelativeHumidityPct, t.LightIntensityLux, t.NoiseLevelDB, recordedAt).Scan(&t.TelemetryID, &t.RecordedAt)
	if err != nil {
		return nil, err
	}
	return t, nil
}

func (r *pgxRepository) GetLatestEnvironmentalTelemetry(ctx context.Context, zoneID string, limit int) ([]*EnvironmentalTelemetry, error) {
	if r.db == nil {
		return nil, fmt.Errorf("database connection is nil")
	}
	if limit <= 0 {
		limit = 10
	} else if limit > 100 {
		limit = 100
	}

	query := `SELECT telemetry_id, zone_id, temperature_c, relative_humidity_pct, light_intensity_lux, noise_level_db, recorded_at
	          FROM facilities.environmental_telemetry
	          WHERE ($1 = '' OR zone_id::text = $1 OR zone_id IN (SELECT zone_id FROM facilities.location_zones WHERE name = $1))
	          ORDER BY recorded_at DESC
	          LIMIT $2`
	rows, err := r.db.Query(ctx, query, zoneID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []*EnvironmentalTelemetry
	for rows.Next() {
		var t EnvironmentalTelemetry
		if err := rows.Scan(&t.TelemetryID, &t.ZoneID, &t.TemperatureC, &t.RelativeHumidityPct, &t.LightIntensityLux, &t.NoiseLevelDB, &t.RecordedAt); err != nil {
			return nil, err
		}
		list = append(list, &t)
	}
	return list, rows.Err()
}


