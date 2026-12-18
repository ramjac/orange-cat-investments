package facilities

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/orange-cat-investments/oci/internal/repository/facilities"
	"github.com/orange-cat-investments/oci/pkg/telemetry"
)

type Service interface {
	GetAsset(ctx context.Context, id string) (*facilities.HardwareAsset, error)
	ListAssets(ctx context.Context, limit int32, cursorCreatedAt *time.Time, cursorID *string, assetType ...*string) ([]*facilities.HardwareAsset, error)
	CreateAsset(ctx context.Context, serialNumber, assetType, model, zoneID string) (*facilities.HardwareAsset, error)
	RecordAssetHeartbeat(ctx context.Context, serialNumber string, observedAt time.Time) (*facilities.HardwareAsset, error)
	ListAssetConnectivity(ctx context.Context, zoneID *string, staleAfterSeconds int32) ([]*facilities.AssetConnectivity, error)
	SyncMaintenanceLogs(ctx context.Context, logs []*facilities.MaintenanceLog) ([]*facilities.MaintenanceLog, error)
	CreateFirmwareRelease(ctx context.Context, release *facilities.FirmwareRelease) (*facilities.FirmwareRelease, error)
	ListFirmwareReleases(ctx context.Context, deviceType string) ([]*facilities.FirmwareRelease, error)
	TriggerOTAUpdate(ctx context.Context, assetIDs []string, releaseID string) ([]*facilities.DeviceOTAJob, error)
	ListOTAJobs(ctx context.Context, assetID string) ([]*facilities.DeviceOTAJob, error)

	IngestEnvironmentalTelemetry(ctx context.Context, payload map[string]interface{}) (map[string]interface{}, error)
	GetLatestEnvironmentalTelemetry(ctx context.Context, zoneID string, limit int) ([]*facilities.EnvironmentalTelemetry, error)
	ControlPTZ(ctx context.Context, cameraID string, payload map[string]interface{}) (map[string]interface{}, error)
	CalibrateCameraLens(ctx context.Context, cameraID string) (map[string]interface{}, error)
}

type facilitiesService struct {
	repo facilities.Repository
}

func NewService(repo facilities.Repository) Service {
	return &facilitiesService{repo: repo}
}

func (s *facilitiesService) GetAsset(ctx context.Context, id string) (*facilities.HardwareAsset, error) {
	if id == "" {
		return nil, errors.New("asset id cannot be empty")
	}
	return s.repo.GetAssetByID(ctx, id)
}

func (s *facilitiesService) ListAssets(ctx context.Context, limit int32, cursorCreatedAt *time.Time, cursorID *string, assetType ...*string) ([]*facilities.HardwareAsset, error) {
	if limit <= 0 {
		limit = 20
	}
	return s.repo.ListAssets(ctx, limit, cursorCreatedAt, cursorID, assetType...)
}

func (s *facilitiesService) CreateAsset(ctx context.Context, serialNumber, assetType, model, zoneID string) (*facilities.HardwareAsset, error) {
	if serialNumber == "" || assetType == "" {
		return nil, errors.New("serial number and asset type are required")
	}

	asset := &facilities.HardwareAsset{
		SerialNumber: serialNumber,
		AssetType:    assetType,
		Model:        model,
		Status:       "active",
	}
	if zoneID != "" {
		asset.ZoneID = &zoneID
	}

	return s.repo.CreateAsset(ctx, asset)
}

func (s *facilitiesService) RecordAssetHeartbeat(ctx context.Context, serialNumber string, observedAt time.Time) (*facilities.HardwareAsset, error) {
	if serialNumber == "" {
		return nil, errors.New("serial_number is required")
	}
	if observedAt.IsZero() {
		observedAt = time.Now().UTC()
	}
	return s.repo.RecordAssetHeartbeat(ctx, serialNumber, observedAt)
}

func (s *facilitiesService) ListAssetConnectivity(ctx context.Context, zoneID *string, staleAfterSeconds int32) ([]*facilities.AssetConnectivity, error) {
	if staleAfterSeconds <= 0 {
		staleAfterSeconds = facilities.DefaultHeartbeatStaleSeconds
	}
	return s.repo.ListAssetConnectivity(ctx, zoneID, staleAfterSeconds)
}

func (s *facilitiesService) SyncMaintenanceLogs(ctx context.Context, logs []*facilities.MaintenanceLog) ([]*facilities.MaintenanceLog, error) {
	if len(logs) == 0 {
		return []*facilities.MaintenanceLog{}, nil
	}
	for _, l := range logs {
		if l.AssetID == "" || l.QRCodeScanned == "" {
			return nil, errors.New("asset_id and qr_code_scanned are required for each maintenance log")
		}
	}
	return s.repo.BatchInsertMaintenanceLogs(ctx, logs)
}

func (s *facilitiesService) CreateFirmwareRelease(ctx context.Context, release *facilities.FirmwareRelease) (*facilities.FirmwareRelease, error) {
	if release == nil || release.DeviceType == "" || release.Version == "" || release.FileURL == "" {
		return nil, errors.New("device_type, version, and file_url are required")
	}
	return s.repo.CreateFirmwareRelease(ctx, release)
}

func (s *facilitiesService) ListFirmwareReleases(ctx context.Context, deviceType string) ([]*facilities.FirmwareRelease, error) {
	return s.repo.ListFirmwareReleases(ctx, deviceType)
}

func (s *facilitiesService) TriggerOTAUpdate(ctx context.Context, assetIDs []string, releaseID string) ([]*facilities.DeviceOTAJob, error) {
	if len(assetIDs) == 0 || releaseID == "" {
		return nil, errors.New("asset_ids and release_id are required")
	}
	jobs := make([]*facilities.DeviceOTAJob, len(assetIDs))
	for i, assetID := range assetIDs {
		jobs[i] = &facilities.DeviceOTAJob{
			AssetID:   assetID,
			ReleaseID: releaseID,
		}
	}
	return s.repo.BatchCreateOTAJobs(ctx, jobs)
}

func (s *facilitiesService) ListOTAJobs(ctx context.Context, assetID string) ([]*facilities.DeviceOTAJob, error) {
	if assetID == "" {
		return nil, errors.New("asset_id is required")
	}
	return s.repo.ListOTAJobsByAsset(ctx, assetID)
}

func getFloat(m map[string]interface{}, key string) float64 {
	if val, ok := m[key]; ok {
		switch v := val.(type) {
		case float64:
			return v
		case float32:
			return float64(v)
		case int:
			return float64(v)
		case int64:
			return float64(v)
		}
	}
	return 0
}

func getString(m map[string]interface{}, key string) string {
	if val, ok := m[key]; ok {
		if s, ok := val.(string); ok {
			return s
		}
	}
	return ""
}

func (s *facilitiesService) IngestEnvironmentalTelemetry(ctx context.Context, payload map[string]interface{}) (map[string]interface{}, error) {
	zoneID := getString(payload, "zone_id")
	if zoneID == "" {
		return nil, errors.New("zone_id is required for environmental telemetry")
	}

	temp := getFloat(payload, "temperature_c")
	humidity := getFloat(payload, "relative_humidity_pct")
	lux := getFloat(payload, "light_intensity_lux")
	noise := getFloat(payload, "noise_level_db")

	rec, err := s.repo.RecordEnvironmentalTelemetry(ctx, &facilities.EnvironmentalTelemetry{
		ZoneID:              zoneID,
		TemperatureC:        temp,
		RelativeHumidityPct: humidity,
		LightIntensityLux:   lux,
		NoiseLevelDB:        noise,
		RecordedAt:          time.Now().UTC(),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to persist environmental telemetry: %w", err)
	}
	telemetry.RecordHabitatEnvironment(ctx, zoneID, temp, humidity, lux, noise)

	return map[string]interface{}{
		"status":         "ingested",
		"telemetry_id":   rec.TelemetryID,
		"telemetry_type": "environmental_hvac_lux_db",
		"record":         rec,
	}, nil
}

func (s *facilitiesService) GetLatestEnvironmentalTelemetry(ctx context.Context, zoneID string, limit int) ([]*facilities.EnvironmentalTelemetry, error) {
	return s.repo.GetLatestEnvironmentalTelemetry(ctx, zoneID, limit)
}

func (s *facilitiesService) ControlPTZ(ctx context.Context, cameraID string, payload map[string]interface{}) (map[string]interface{}, error) {
	return map[string]interface{}{"camera_id": cameraID, "status": "ptz_adjusted", "payload": payload}, nil
}

func (s *facilitiesService) CalibrateCameraLens(ctx context.Context, cameraID string) (map[string]interface{}, error) {
	return map[string]interface{}{"camera_id": cameraID, "status": "lens_calibrated"}, nil
}
