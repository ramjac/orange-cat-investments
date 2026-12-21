package internalbll

import (
	"context"
	"log/slog"
	"testing"

	facilitiesv1 "github.com/orange-cat-investments/oci/pkg/gen/go/facilities/v1"
	"github.com/orange-cat-investments/oci/pkg/grpcutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// stubRecordingFacilitiesClient captures CreateFirmwareRelease calls so tests
// can assert that rejected releases never reach the domain API (and therefore
// never hit the transactional outbox).
type stubRecordingFacilitiesClient struct {
	facilitiesv1.FacilitiesServiceClient
	calls []*facilitiesv1.CreateFirmwareReleaseRequest
}

func (s *stubRecordingFacilitiesClient) CreateFirmwareRelease(ctx context.Context, in *facilitiesv1.CreateFirmwareReleaseRequest) (*facilitiesv1.CreateFirmwareReleaseResponse, error) {
	s.calls = append(s.calls, in)
	return &facilitiesv1.CreateFirmwareReleaseResponse{}, nil
}

// TestCreateFirmwareRelease_RejectsUnsignedOrMalformed verifies Phase 12 (7.52):
// internal-bll rejects firmware releases with an empty cosign_signature or a
// non-SHA-256-hex checksum with InvalidArgument (HTTP 400 at the BFF) before
// the domain API persists them, so oci-worker never DLQs unsigned OTA events.
func TestCreateFirmwareRelease_RejectsUnsignedOrMalformed(t *testing.T) {
	const validChecksum = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

	tests := []struct {
		name        string
		request     *facilitiesv1.CreateFirmwareReleaseRequest
		wantMessage string
	}{
		{
			name: "empty cosign signature",
			request: &facilitiesv1.CreateFirmwareReleaseRequest{
				DeviceType: "edge_camera",
				Version:    "2.2.1",
				FileURL:    "https://example.invalid/fw.bin",
				Checksum:   validChecksum,
			},
			wantMessage: "cosign_signature is required",
		},
		{
			name: "whitespace-only cosign signature",
			request: &facilitiesv1.CreateFirmwareReleaseRequest{
				DeviceType:      "edge_camera",
				Version:         "2.2.2",
				FileURL:         "https://example.invalid/fw.bin",
				Checksum:        validChecksum,
				CosignSignature: "   ",
			},
			wantMessage: "cosign_signature is required",
		},
		{
			name: "empty checksum",
			request: &facilitiesv1.CreateFirmwareReleaseRequest{
				DeviceType:      "edge_camera",
				Version:         "2.2.3",
				FileURL:         "https://example.invalid/fw.bin",
				CosignSignature: "ZmFrZS1zaWduYXR1cmU=",
			},
			wantMessage: "SHA-256 hex digest",
		},
		{
			name: "non-hex checksum",
			request: &facilitiesv1.CreateFirmwareReleaseRequest{
				DeviceType:      "edge_camera",
				Version:         "2.2.4",
				FileURL:         "https://example.invalid/fw.bin",
				Checksum:        "zzb0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
				CosignSignature: "ZmFrZS1zaWduYXR1cmU=",
			},
			wantMessage: "SHA-256 hex digest",
		},
		{
			name: "truncated checksum",
			request: &facilitiesv1.CreateFirmwareReleaseRequest{
				DeviceType:      "edge_camera",
				Version:         "2.2.5",
				FileURL:         "https://example.invalid/fw.bin",
				Checksum:        validChecksum[:63],
				CosignSignature: "ZmFrZS1zaWduYXR1cmU=",
			},
			wantMessage: "SHA-256 hex digest",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubRecordingFacilitiesClient{}
			srv := NewServer(nil, stub, nil, nil, slog.Default())

			_, err := srv.CreateFirmwareRelease(grpcutil.WithIncomingActor(context.Background(), grpcutil.ActorContext{ActorID: "emp-human-fac", Role: "facilities"}), tc.request)
			require.Error(t, err)
			assert.Equal(t, codes.InvalidArgument, status.Code(err))
			assert.Contains(t, err.Error(), tc.wantMessage)
			assert.Empty(t, stub.calls, "rejected release must not reach the domain API outbox")
		})
	}
}

// TestCreateFirmwareRelease_ForwardsSignedRelease verifies that a release with
// a non-empty signature and a whitespace-padded SHA-256 hex checksum is accepted
// and forwarded with the checksum trimmed, so it fits the domain API's
// facilities.firmware_releases.checksum VARCHAR(64) column.
func TestCreateFirmwareRelease_ForwardsSignedRelease(t *testing.T) {
	const validChecksum = "E3B0C44298FC1C149AFBF4C8996FB92427AE41E4649B934CA495991B7852B855"
	stub := &stubRecordingFacilitiesClient{}
	srv := NewServer(nil, stub, nil, nil, slog.Default())

	req := &facilitiesv1.CreateFirmwareReleaseRequest{
		DeviceType:      "edge_camera",
		Version:         "2.2.6",
		FileURL:         "https://example.invalid/fw.bin",
		Checksum:        " " + validChecksum + " ",
		CosignSignature: "ZmFrZS1zaWduYXR1cmU=",
		Status:          "published",
	}
	_, err := srv.CreateFirmwareRelease(grpcutil.WithIncomingActor(context.Background(), grpcutil.ActorContext{ActorID: "emp-human-fac", Role: "facilities"}), req)
	require.NoError(t, err)
	require.Len(t, stub.calls, 1)
	assert.Same(t, req, stub.calls[0])
	assert.Equal(t, validChecksum, stub.calls[0].Checksum)
}