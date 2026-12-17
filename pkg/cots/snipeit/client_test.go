package snipeit

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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
	assert.Equal(t, int64(7), asset.AssignedTo.ID)
	assert.Equal(t, "Deployed", asset.StatusLabel.Name)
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
	assert.Equal(t, "Ready to Deploy", asset.StatusLabel.Name)
}

func TestSnipeITClient_CreateAssetRecoveryTicket(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/users":
			w.Write([]byte(`{"total":1,"rows":[{"id":9,"username":"rick.newhire","employee_num":"emp-human-rick"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/hardware":
			w.Write([]byte(`{"total":1,"rows":[{"id":10,"asset_tag":"MBP-001","name":"MacBook Pro 16","assigned_to":{"id":9,"username":"rick.newhire","type":"App\\Models\\User"}}]}`))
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
	assert.Equal(t, "Ready to Deploy", ticket.Assets[0].StatusLabel.Name)
}

func TestSnipeITClient_ListAssignedAssetsByUser_DecodesNestedModelObject(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/hardware", r.URL.Path)
		assert.Equal(t, "9", r.URL.Query().Get("assigned_to"))
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"total":2,"rows":[
			{"id":10,"asset_tag":"MBP-001","name":"MacBook Pro 16","model":{"id":3,"name":"MacBook Pro","model_number":"MBP-16"},"assigned_to":{"id":9,"username":"rick.newhire","type":"App\\Models\\User"}},
			{"id":11,"asset_tag":"BADGE-001","name":"Security Badge","model":"Access Badge","assigned_to":{"id":9,"username":"rick.newhire","type":"App\\Models\\User"}}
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
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/statuslabels" {
			w.Write([]byte(`{"rows":[{"id":2,"name":"Ready to Deploy","archived":false}]}`))
			return
		}
		assert.Equal(t, "/api/v1/hardware", r.URL.Path)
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
	var createdBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/statuslabels" {
			w.Write([]byte(`{"rows":[{"id":2,"name":"Ready to Deploy","archived":false}]}`))
			return
		}
		assert.Equal(t, "/api/v1/hardware", r.URL.Path)
		if err := json.NewDecoder(r.Body).Decode(&createdBody); err != nil {
			t.Errorf("decode created asset payload: %v", err)
		}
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
	require.NotNil(t, createdBody)
	assert.Equal(t, float64(2), createdBody["status_id"])
}

// TestSnipeITClient_ListAssignedAssetsByUser_FiltersLiveObjectShape guards
// the live assignment-list flow: this Snipe-IT build ignores most list
// filters, serializes assigned_to as a nested user object (or null), and
// persists the FQCN owner type, so the client must decode that shape and
// filter client-side or onboarding re-runs would re-provision a laptop that
// is already checked out.
func TestSnipeITClient_ListAssignedAssetsByUser_FiltersLiveObjectShape(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/hardware", r.URL.Path)
		q := r.URL.Query()
		assert.Equal(t, "4", q.Get("assigned_to"))
		assert.Equal(t, "App\\Models\\User", q.Get("assigned_type"))
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"total":3,"rows":[
			{"id":3,"asset_tag":"MBP-a","name":"Laptop","model":{"id":1,"name":"MBP 16"},
			 "status_label":{"id":2,"name":"Ready to Deploy","status_type":"deployable"},
			 "created_at":{"datetime":"2026-12-15 18:56:56","formatted":"2026-12-15 06:56 PM"},
			 "assigned_to":{"id":4,"username":"nala.simba","name":"Nala Simba","type":"App\\Models\\User"}},
			{"id":4,"asset_tag":"MBP-b","name":"Laptop","model":{"id":1,"name":"MBP 16"},
			 "status_label":{"id":2,"name":"Ready to Deploy","status_type":"deployable"},
			 "assigned_to":{"id":5,"username":"rick.newhire","name":"Rick Newhire","type":"App\\Models\\User"}},
			{"id":1,"asset_tag":"MBP-POOL","name":"Pool","model":{"id":1,"name":"MBP 16"},"status_label":null,"assigned_to":null}]}`))
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, APIKey: "snipe-key"})

	assets, err := client.ListAssignedAssetsByUser(context.Background(), 4)
	require.NoError(t, err)
	require.Len(t, assets, 1)
	assert.Equal(t, int64(3), assets[0].ID)
	assert.Equal(t, "nala.simba", assets[0].AssignedTo.Username)
}

func TestSnipeITClient_FindAssetByTag(t *testing.T) {
	t.Run("matches live shape when the list filter is ignored", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/v1/hardware", r.URL.Path)
			q := r.URL.Query()
			assert.Equal(t, "MBP-018f3a9ae99970008000000000000099", q.Get("asset_tag"))
			// The in-cluster build ignores the filter and answers with
			// every asset, including the checked-in one (assigned_to null).
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"total":3,"rows":[
				{"id":3,"asset_tag":"MBP-018f3a9ae99970008000000000000099","name":"Laptop",
				 "model":{"id":1,"name":"MBP 16"},
				 "status_label":{"id":2,"name":"Ready to Deploy","status_type":"deployable"},
				 "created_at":{"datetime":"2026-12-15 18:56:56","formatted":"2026-12-15 06:56 PM"},
				 "assigned_to":null},
				{"id":4,"asset_tag":"MBP-018f3a9ae00570008000000000000005","name":"Laptop",
				 "model":{"id":1,"name":"MBP 16"},
				 "assigned_to":{"id":5,"username":"rick.newhire","name":"Rick Newhire","type":"App\\Models\\User"}}]}`))
		}))
		defer server.Close()

		client := NewClient(Config{BaseURL: server.URL, APIKey: "snipe-key"})

		asset, err := client.FindAssetByTag(context.Background(), "MBP-018f3a9ae99970008000000000000099")
		require.NoError(t, err)
		require.NotNil(t, asset)
		assert.Equal(t, int64(3), asset.ID)
		assert.Zero(t, asset.AssignedTo.OwnerID())
	})

	t.Run("returns nil when no asset carries the tag", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"total":1,"rows":[
				{"id":1,"asset_tag":"MBP-DEPLOY-POOL","name":"Pool","model":{"id":1,"name":"MBP 16"},"assigned_to":null}]}`))
		}))
		defer server.Close()

		client := NewClient(Config{BaseURL: server.URL, APIKey: "snipe-key"})

		asset, err := client.FindAssetByTag(context.Background(), "MBP-missing")
		require.NoError(t, err)
		assert.Nil(t, asset)
	})

	t.Run("empty tag is rejected", func(t *testing.T) {
		client := NewClient(Config{BaseURL: "http://127.0.0.1:1", APIKey: "snipe-key"})
		asset, err := client.FindAssetByTag(context.Background(), "")
		require.Error(t, err)
		assert.Nil(t, asset)
	})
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

func TestSnipeITClient_Retries429HonoringRetryAfter(t *testing.T) {
	var attempts int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"message":"Too many requests. Try again in 0 seconds"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"rows":[{"id":3,"first_name":"Nala"}]}`))
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, APIKey: "snipe-key"})
	user, err := client.FindUserByEmployeeNum(context.Background(), "emp-1")
	require.NoError(t, err)
	require.NotNil(t, user)
	assert.Equal(t, int64(3), user.ID)
	assert.Equal(t, 2, attempts)
}

func TestSnipeITClient_Retries429WithoutRetryAfter(t *testing.T) {
	var attempts int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"message":"Too many requests"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"rows":[]}`))
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, APIKey: "snipe-key"})
	user, err := client.FindUserByEmployeeNum(context.Background(), "emp-1")
	require.NoError(t, err)
	assert.Nil(t, user)
	assert.Equal(t, 2, attempts)
}

func TestSnipeITClient_429ExhaustsBoundedRetries(t *testing.T) {
	var attempts int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"message":"Too many requests. Try again in 31 seconds"}`))
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, APIKey: "snipe-key"})
	_, err := client.FindUserByEmployeeNum(context.Background(), "emp-1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "429")
	assert.Equal(t, 4, attempts)
}

func TestSnipeITClient_NoRetryOnNon429Errors(t *testing.T) {
	var attempts int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"message":"internal error"}`))
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, APIKey: "snipe-key"})
	_, err := client.GetAsset(context.Background(), 10)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "500")
	assert.Equal(t, 1, attempts)
}

func TestSnipeITClient_429RetryHoldsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"message":"Too many requests. Try again in 60 seconds"}`))
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, APIKey: "snipe-key"})
	done := make(chan error, 1)
	go func() {
		_, err := client.FindUserByEmployeeNum(ctx, "emp-1")
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		require.Error(t, err)
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("execute did not honor context cancellation during the retry wait")
	}
}
