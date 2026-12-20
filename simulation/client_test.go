package simulation

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type samplePayload struct {
	Title     string   `json:"title"`
	Content   string   `json:"content"`
	Author    string   `json:"author"`
	ShareWith []string `json:"share_with"`
}

func BenchmarkRequestBodyCreation(b *testing.B) {
	smallPayload := samplePayload{
		Title:     "Zero-Trust Microservices & PKI Security Standard",
		Content:   "This is a detailed document outlining security specifications for microservices.",
		Author:    "emp-human-frank",
		ShareWith: []string{"emp-human-alice", "emp-human-rick", "emp-human-bob"},
	}

	largeContent := make([]byte, 10000)
	for i := range largeContent {
		largeContent[i] = 'a'
	}
	largePayload := samplePayload{
		Title:     "Large System Architecture Document",
		Content:   string(largeContent),
		Author:    "emp-human-frank",
		ShareWith: []string{"emp-human-alice", "emp-human-rick", "emp-human-bob"},
	}

	b.Run("SmallPayload_JsonMarshal", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			data, err := json.Marshal(smallPayload)
			if err != nil {
				b.Fatal(err)
			}
			_ = bytes.NewReader(data)
		}
	})

	b.Run("SmallPayload_BytesBufferEncoder", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			var buf bytes.Buffer
			if err := json.NewEncoder(&buf).Encode(smallPayload); err != nil {
				b.Fatal(err)
			}
			_ = &buf
		}
	})

	b.Run("LargePayload_JsonMarshal", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			data, err := json.Marshal(largePayload)
			if err != nil {
				b.Fatal(err)
			}
			_ = bytes.NewReader(data)
		}
	})

	b.Run("LargePayload_BytesBufferEncoder", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			var buf bytes.Buffer
			if err := json.NewEncoder(&buf).Encode(largePayload); err != nil {
				b.Fatal(err)
			}
			_ = &buf
		}
	})
}

func TestClientDoWithBody(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		assert.Contains(t, string(body), "emp-human-frank")

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok"}`))
	})

	server := httptest.NewServer(handler)
	defer server.Close()

	c := &Client{bffURL: server.URL,

		httpClient: server.Client(),
	}

	payload := samplePayload{
		Title:     "Zero-Trust Microservices & PKI Security Standard",
		Content:   "This is a detailed document outlining security specifications for microservices.",
		Author:    "emp-human-frank",
		ShareWith: []string{"emp-human-alice", "emp-human-rick", "emp-human-bob"},
	}

	resp, respBytes, err := c.Do(context.Background(), "POST", "/test", payload)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.JSONEq(t, `{"status":"ok"}`, string(respBytes))
}

func TestDoForgejoAsTokenHandling(t *testing.T) {
	var capturedAuth string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	})

	server := httptest.NewServer(handler)
	defer server.Close()

	c := &Client{bffURL: server.URL,
		forgejoURL: server.URL,
		httpClient: server.Client(),
	}

	// Helper to clear environment variables after test
	defer func() {
		t.Setenv("FORGEJO_TOKEN", "")
		t.Setenv("FORGEJO_ELISE_TOKEN", "")
		t.Setenv("FORGEJO_MARCUS_TOKEN", "")
	}()

	t.Run("No token env vars set", func(t *testing.T) {
		t.Setenv("FORGEJO_TOKEN", "")
		t.Setenv("FORGEJO_ELISE_TOKEN", "")
		t.Setenv("FORGEJO_MARCUS_TOKEN", "")
		capturedAuth = "SENTINEL"

		resp, _, err := c.DoForgejoAs(context.Background(), "emp-human-elise", "GET", "/api/v1/user", nil)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Empty(t, capturedAuth, "Expected no Authorization header when tokens are unset")
	})

	t.Run("Elise token set", func(t *testing.T) {
		t.Setenv("FORGEJO_TOKEN", "default-token")
		t.Setenv("FORGEJO_ELISE_TOKEN", "elise-secret-token")
		t.Setenv("FORGEJO_MARCUS_TOKEN", "")

		resp, _, err := c.DoForgejoAs(context.Background(), "emp-human-elise", "GET", "/api/v1/user", nil)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "token elise-secret-token", capturedAuth)
	})

	t.Run("Marcus token set", func(t *testing.T) {
		t.Setenv("FORGEJO_TOKEN", "default-token")
		t.Setenv("FORGEJO_ELISE_TOKEN", "")
		t.Setenv("FORGEJO_MARCUS_TOKEN", "marcus-secret-token")

		resp, _, err := c.DoForgejoAs(context.Background(), "emp-human-marcus", "GET", "/api/v1/user", nil)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "token marcus-secret-token", capturedAuth)
	})

	t.Run("Fallback to general token for unknown user", func(t *testing.T) {
		t.Setenv("FORGEJO_TOKEN", "general-token")
		t.Setenv("FORGEJO_ELISE_TOKEN", "")
		t.Setenv("FORGEJO_MARCUS_TOKEN", "")

		resp, _, err := c.DoForgejoAs(context.Background(), "emp-human-other", "GET", "/api/v1/user", nil)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "token general-token", capturedAuth)
	})
}

func TestClient_TokensFile(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "tokens-*.json")
	require.NoError(t, err)
	defer os.Remove(tmpFile.Name())

	client, err := NewClient(&Config{})
	require.NoError(t, err)

	client.SetPersonaToken("emp-human-elise", "elise-tok-123")
	client.SetPersonaToken("emp-human-marcus", "marcus-tok-456")
	client.SetCSRFToken("cust-active-chloe", "csrf-chloe-789")

	err = client.SaveTokensFile(tmpFile.Name())
	require.NoError(t, err)

	newClient, err := NewClient(&Config{
		TokensFile: tmpFile.Name(),
	})
	require.NoError(t, err)

	assert.Equal(t, "elise-tok-123", newClient.GetPersonaToken("emp-human-elise"))
	assert.Equal(t, "marcus-tok-456", newClient.GetPersonaToken("emp-human-marcus"))
	assert.Equal(t, "csrf-chloe-789", newClient.GetCSRFToken("cust-active-chloe"))
}

func TestClient_StrictTLSWithCACert(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	caFile := filepath.Join(t.TempDir(), "test-ca.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	require.NoError(t, os.WriteFile(caFile, certPEM, 0600))

	client, err := NewClient(&Config{CACertFile: caFile})
	require.NoError(t, err)
	resp, err := client.httpClient.Get(srv.URL)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	// Generate an unrelated self-signed CA cert to prove strict verification rejects untrusted peers.
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(99),
		Subject:      pkix.Name{CommonName: "untrusted-ca"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IsCA:         true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	require.NoError(t, err)
	wrongCAFile := filepath.Join(t.TempDir(), "wrong-ca.pem")
	require.NoError(t, os.WriteFile(wrongCAFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))

	t.Setenv("OCI_CA_CERT_FILE", wrongCAFile)
	strictWrong, err := NewClient(&Config{})
	require.NoError(t, err)
	_, err = strictWrong.httpClient.Get(srv.URL)
	require.Error(t, err)
}
