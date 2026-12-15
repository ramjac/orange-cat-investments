package zitadel

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateHumanUser_Success(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/v2beta/users/human", r.URL.Path)
		assert.Equal(t, "Bearer sa-pat-123", r.Header.Get("Authorization"))
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		require.NoError(t, json.NewDecoder(r.Body).Decode(&gotBody))
		// The AddHumanUser gRPC-gateway binding answers 200 OK on success.
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `{"userId":"179305834397872194","details":{"sequence":1}}`)
	}))
	t.Cleanup(srv.Close)

	client := NewClient(Config{
		BaseURL:        srv.URL,
		OrganizationID: "org-42",
		Token:          "sa-pat-123",
	})
	res, err := client.CreateHumanUser(context.Background(), CreateHumanUserParams{
		UserID:      "1a2b3c4d-0000-7000-8000-000000000099",
		Username:    "1a2b3c4d-0000-7000-8000-000000000099",
		Email:       "arthur@oci.local",
		DisplayName: "Arthur Pendelton",
		GivenName:   "Arthur",
		FamilyName:  "Pendelton",
		Password:    "Sup3r-Secret!",
	})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, "179305834397872194", res.UserID)

	assert.Equal(t, "1a2b3c4d-0000-7000-8000-000000000099", gotBody["userId"])
	assert.Equal(t, "1a2b3c4d-0000-7000-8000-000000000099", gotBody["username"])
	org, ok := gotBody["organization"].(map[string]any)
	require.True(t, ok, "organization object missing")
	assert.Equal(t, "org-42", org["orgId"])
	profile, ok := gotBody["profile"].(map[string]any)
	require.True(t, ok, "profile object missing")
	assert.Equal(t, "Arthur", profile["givenName"])
	assert.Equal(t, "Pendelton", profile["familyName"])
	assert.Equal(t, "Arthur Pendelton", profile["displayName"])
	email, ok := gotBody["email"].(map[string]any)
	require.True(t, ok, "email object missing")
	assert.Equal(t, "arthur@oci.local", email["email"])
	assert.Equal(t, true, email["isVerified"])
	password, ok := gotBody["password"].(map[string]any)
	require.True(t, ok, "password object missing")
	assert.Equal(t, "Sup3r-Secret!", password["password"])
	assert.Equal(t, false, password["changeRequired"])
}

func TestCreateHumanUser_AcceptsCreatedStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprint(w, `{"userId":"179305834397872195"}`)
	}))
	t.Cleanup(srv.Close)

	client := NewClient(Config{
		BaseURL:        srv.URL,
		OrganizationID: "org-42",
		Token:          "sa-pat-123",
	})
	res, err := client.CreateHumanUser(context.Background(), CreateHumanUserParams{
		UserID:   "2b3c4d5e-0000-7000-8000-000000000099",
		Username: "2b3c4d5e-0000-7000-8000-000000000099",
		Email:    "beth@oci.local",
		Password: "Sup3r-Secret2!",
	})
	require.NoError(t, err, "gateways that answer 201 Created must stay accepted")
	assert.Equal(t, "179305834397872195", res.UserID)
}

func TestCreateHumanUser_InstanceDomainHostOverride(t *testing.T) {
	var gotHost string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprint(w, `{"userId":"u-1"}`)
	}))
	t.Cleanup(srv.Close)

	client := NewClient(Config{
		BaseURL:        srv.URL,
		OrganizationID: "org-42",
		InstanceDomain: "auth.oci.local",
		Token:          "sa-pat-123",
	})
	_, err := client.CreateHumanUser(context.Background(), CreateHumanUserParams{
		Username: "u-1", Email: "u@oci.local", GivenName: "U", FamilyName: "One", Password: "x",
	})
	require.NoError(t, err)
	assert.Equal(t, "auth.oci.local", gotHost)
}

func TestCreateHumanUser_DuplicateConflict(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = fmt.Fprint(w, `{"code":6,"message":"Already exists: User"}`)
	}))
	t.Cleanup(srv.Close)

	client := NewClient(Config{BaseURL: srv.URL, OrganizationID: "org-42", Token: "t"})
	_, err := client.CreateHumanUser(context.Background(), CreateHumanUserParams{
		Username: "dup", Email: "d@oci.local", GivenName: "D", FamilyName: "Up", Password: "x",
	})
	require.Error(t, err)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr)
	assert.True(t, apiErr.IsConflict())
	assert.False(t, apiErr.IsUnauthenticated())
	assert.Contains(t, err.Error(), "Already exists: User")
}

func TestCreateHumanUser_Unauthenticated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, `{"code":16,"message":"UNAUTHENTICATED"}`)
	}))
	t.Cleanup(srv.Close)

	client := NewClient(Config{BaseURL: srv.URL, OrganizationID: "org-42", Token: "bad"})
	_, err := client.CreateHumanUser(context.Background(), CreateHumanUserParams{
		Username: "u", Email: "u@oci.local", GivenName: "U", FamilyName: "X", Password: "x",
	})
	require.Error(t, err)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr)
	assert.True(t, apiErr.IsUnauthenticated())
	assert.False(t, apiErr.IsConflict())
}

func TestCreateHumanUser_MalformedSuccessBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprint(w, `{"details":{}}`)
	}))
	t.Cleanup(srv.Close)

	client := NewClient(Config{BaseURL: srv.URL, OrganizationID: "org-42", Token: "t"})
	_, err := client.CreateHumanUser(context.Background(), CreateHumanUserParams{
		Username: "u", Email: "u@oci.local", GivenName: "U", FamilyName: "X", Password: "x",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty user id")
}

func TestCreateHumanUser_NilClient(t *testing.T) {
	var client *Client
	_, err := client.CreateHumanUser(context.Background(), CreateHumanUserParams{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not configured")
}

func TestNewFromEnv(t *testing.T) {
	t.Run("all set", func(t *testing.T) {
		t.Setenv(EnvManagementBaseURL, "http://zitadel-service.oci-core.svc.cluster.local:8080")
		t.Setenv(EnvOrganizationID, "org-1")
		t.Setenv(EnvManagementToken, "pat-1")
		t.Setenv(EnvInstanceDomain, "auth.oci.local")
		client := NewFromEnv()
		require.NotNil(t, client)
		require.NotNil(t, client.CreateHumanUser)
	})
	for missing, env := range map[string]string{
		"base url": EnvManagementBaseURL,
		"org id":   EnvOrganizationID,
		"token":    EnvManagementToken,
	} {
		t.Run(missing, func(t *testing.T) {
			t.Setenv(EnvManagementBaseURL, "http://zitadel:8080")
			t.Setenv(EnvOrganizationID, "org-1")
			t.Setenv(EnvManagementToken, "pat-1")
			t.Setenv(EnvInstanceDomain, "")
			if env != "" {
				t.Setenv(env, "")
			}
			assert.Nil(t, NewFromEnv())
		})
	}
}

func TestSplitDisplayName(t *testing.T) {
	given, family := SplitDisplayName("")
	assert.Equal(t, "", given)
	assert.Equal(t, "", family)

	given, family = SplitDisplayName("Garfield")
	assert.Equal(t, "Garfield", given)
	assert.Equal(t, "Garfield", family)

	given, family = SplitDisplayName("Arthur J. Pendelton")
	assert.Equal(t, "Arthur", given)
	assert.Equal(t, "J. Pendelton", family)
}
