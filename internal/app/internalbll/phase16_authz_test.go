package internalbll

import (
	"context"
	"testing"

	facilitiesv1 "github.com/orange-cat-investments/oci/pkg/gen/go/facilities/v1"
	workforcev1 "github.com/orange-cat-investments/oci/pkg/gen/go/workforce/v1"
	"github.com/orange-cat-investments/oci/pkg/grpcutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func actorCtx(role string) context.Context {
	return grpcutil.WithIncomingActor(context.Background(), grpcutil.ActorContext{ActorID: "emp-test", Role: role})
}

func TestPhase16_FacilitiesAndIncidentAuthz(t *testing.T) {
	srv := NewServer(&mockWFForIncident{}, &stubRecordingFacilitiesClient{}, nil, nil, nil, Config{})

	// No actor metadata: fail closed.
	_, err := srv.CreateIncident(context.Background(), &workforcev1.CreateIncidentRequest{Title: "t", Description: "d"})
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	// Staff may create incidents but may not change status.
	_, err = srv.CreateIncident(actorCtx("staff"), &workforcev1.CreateIncidentRequest{Title: "t", Description: "d"})
	require.NoError(t, err)
	_, err = srv.UpdateIncidentStatus(actorCtx("staff"), &workforcev1.UpdateIncidentStatusRequest{IncidentID: "inc-1", Status: "resolved"})
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	// Staff may not publish firmware or trigger OTA; facilities may.
	_, err = srv.CreateFirmwareRelease(actorCtx("staff"), &facilitiesv1.CreateFirmwareReleaseRequest{DeviceType: "edge_camera", Version: "1.0.0", CosignSignature: "sig", Checksum: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"})
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = srv.TriggerOTARollout(actorCtx("staff"), &facilitiesv1.CreateOTAJobRequest{ReleaseID: "rel-1", AssetIDs: []string{"asset-1"}})
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = srv.CreateFirmwareRelease(actorCtx("facilities"), &facilitiesv1.CreateFirmwareReleaseRequest{DeviceType: "edge_camera", Version: "1.0.0", CosignSignature: "sig", Checksum: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"})
	require.NoError(t, err)
}
