package snipeit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSnipeITClient_CheckoutAsset(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/hardware/10/checkout", r.URL.Path)
		assert.Equal(t, "Bearer snipe-key", r.Header.Get("Authorization"))

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"success","messages":"Asset 10 checked out successfully"}`))
	}))
	defer server.Close()

	client := NewClient(Config{
		BaseURL: server.URL,
		APIKey:  "snipe-key",
	})

	asset, err := client.CheckoutAsset(context.Background(), CheckoutRequest{
		AssetID:        10,
		AssignedUserID: 7,
		Note:           "MacBook Pro provisioned for new hire",
	})
	require.NoError(t, err)
	assert.Equal(t, int64(10), asset.ID)
	assert.Equal(t, "7", asset.AssignedTo)
	assert.Equal(t, "Deployed", asset.StatusLabel)
}

func TestSnipeITClient_CheckinAsset(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/hardware/10/checkin", r.URL.Path)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"success","messages":"Asset checked in"}`))
	}))
	defer server.Close()

	client := NewClient(Config{
		BaseURL: server.URL,
		APIKey:  "snipe-key",
	})

	asset, err := client.CheckinAsset(context.Background(), 10, CheckinRequest{
		AssetID: 10,
		Note:    "Employee separation equipment return",
	})
	require.NoError(t, err)
	assert.Equal(t, int64(10), asset.ID)
	assert.Equal(t, "Ready to Deploy", asset.StatusLabel)
}

func TestSnipeITClient_CreateAssetRecoveryTicket(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/users":
			w.Write([]byte(`{"total":1,"rows":[{"id":9,"username":"rick.newhire","employee_num":"emp-human-rick"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/hardware":
			w.Write([]byte(`{"total":1,"rows":[{"id":10,"asset_tag":"MBP-001","name":"MacBook Pro 16"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/hardware/10/checkin":
			w.Write([]byte(`{"status":"success","messages":"Asset checked in"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client := NewClient(Config{
		BaseURL: server.URL,
		APIKey:  "snipe-key",
	})

	ticket, err := client.CreateAssetRecoveryTicket(context.Background(), "emp-human-rick", "Voluntary Resignation")
	require.NoError(t, err)
	assert.NotEmpty(t, ticket.TicketID)
	assert.Equal(t, "emp-human-rick", ticket.EmployeeID)
	assert.Equal(t, "Pending Recovery", ticket.Status)
	assert.Len(t, ticket.Assets, 1)
	assert.Equal(t, "Ready to Deploy", ticket.Assets[0].StatusLabel)
}

func TestSnipeITClient_ListAssignedAssetsByUser_DecodesNestedModelObject(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/hardware", r.URL.Path)
		assert.Equal(t, "9", r.URL.Query().Get("assigned_to"))
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"total":2,"rows":[
			{"id":10,"asset_tag":"MBP-001","name":"MacBook Pro 16","model":{"id":3,"name":"MacBook Pro","model_number":"MBP-16"}},
			{"id":11,"asset_tag":"BADGE-001","name":"Security Badge","model":"Access Badge"}
		]}`))
	}))
	defer server.Close()

	client := NewClient(Config{
		BaseURL: server.URL,
		APIKey:  "snipe-key",
	})

	assets, err := client.ListAssignedAssetsByUser(context.Background(), 9)
	require.NoError(t, err)
	require.Len(t, assets, 2)
	assert.Equal(t, int64(3), assets[0].Model.ID)
	assert.Equal(t, "MacBook Pro", assets[0].Model.Name)
	assert.Equal(t, "Access Badge", assets[1].Model.Name)
}

// TestSnipeITClient_GetAsset_DecodesTopLevelAsset guards the live single-asset
// response shape: Snipe-IT serializes the asset at the top level (no "payload"
// wrapper) with the model as a nested object and "status" as an object too.
func TestSnipeITClient_GetAsset_DecodesTopLevelAsset(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/hardware/1", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":1,"name":"Deploy Pool Laptop","asset_tag":"MBP-DEPLOY-POOL","serial":"",
			"model":{"id":1,"name":"Apple MacBook Pro 16 (M3 Max)"},"byod":false,"requestable":false,
			"model_number":"MBP16-M3","eol":null,
			"status":{"id":2,"name":"Ready to Deploy","status_type":"deployable","status_meta":"deployable","tag_color":null},
			"assigned_to":null,"assigned_assets_count":0}`))
	}))
	defer server.Close()

	client := NewClient(Config{
		BaseURL: server.URL,
		APIKey:  "snipe-key",
	})

	detail, err := client.GetAsset(context.Background(), 1)
	require.NoError(t, err)
	assert.Equal(t, int64(1), detail.ID)
	assert.Equal(t, "MBP-DEPLOY-POOL", detail.AssetTag)
	assert.Equal(t, "Deploy Pool Laptop", detail.Name)
	require.NotNil(t, detail.Model)
	assert.Equal(t, int64(1), detail.Model.ID)
	assert.Equal(t, "Apple MacBook Pro 16 (M3 Max)", detail.Model.Name)
}

// TestSnipeITClient_GetAsset_UnknownAssetAnswersErrorEnvelope covers the
// Snipe-IT behavior of replying HTTP 200 with a standard error envelope for
// missing or unauthorized assets; the client must fail closed instead of
// returning a zero-value asset.
func TestSnipeITClient_GetAsset_UnknownAssetAnswersErrorEnvelope(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"error","messages":{"object":"Asset","id":-1},"payload":null}`))
	}))
	defer server.Close()

	client := NewClient(Config{
		BaseURL: server.URL,
		APIKey:  "snipe-key",
	})

	detail, err := client.GetAsset(context.Background(), 4242)
	require.Error(t, err)
	assert.Nil(t, detail)
	assert.Contains(t, err.Error(), "4242")
}

// TestSnipeITClient_CreateAsset_RejectsErrorEnvelope covers HTTP 200
// validation-error envelopes from POST /hardware (duplicate asset_tag, bad
// model), which must surface as errors instead of fake-success assets.
func TestSnipeITClient_CreateAsset_RejectsErrorEnvelope(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/hardware", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"error","messages":{"asset_tag":["The asset tag has already been assigned."]},"payload":null}`))
	}))
	defer server.Close()

	client := NewClient(Config{
		BaseURL: server.URL,
		APIKey:  "snipe-key",
	})

	asset, err := client.CreateAsset(context.Background(), NewAssetRequest{
		Name:     "Deploy Pool Laptop",
		AssetTag: "MBP-DEPLOY-POOL",
		ModelID:  1,
	})
	require.Error(t, err)
	assert.Nil(t, asset)
	assert.Contains(t, err.Error(), "already been assigned")
}

func TestSnipeITClient_CreateAsset_DecodesSuccessPayload(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"success","messages":"Asset created","payload":{"id":12,"name":"Deploy Pool Laptop","asset_tag":"MBP-abc123","model_id":1}}`))
	}))
	defer server.Close()

	client := NewClient(Config{
		BaseURL: server.URL,
		APIKey:  "snipe-key",
	})

	asset, err := client.CreateAsset(context.Background(), NewAssetRequest{
		Name:     "Deploy Pool Laptop",
		AssetTag: "MBP-abc123",
		ModelID:  1,
	})
	require.NoError(t, err)
	assert.Equal(t, int64(12), asset.ID)
	assert.Equal(t, "MBP-abc123", asset.AssetTag)
}

func TestSnipeITClient_CheckinAsset_RejectsSaveFailedStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"save_failed","asset":{"id":10,"asset_tag":"MBP-001"}}`))
	}))
	defer server.Close()

	client := NewClient(Config{
		BaseURL: server.URL,
		APIKey:  "snipe-key",
	})

	asset, err := client.CheckinAsset(context.Background(), 10, CheckinRequest{Note: "recovery"})
	require.Error(t, err)
	assert.Nil(t, asset)
}
