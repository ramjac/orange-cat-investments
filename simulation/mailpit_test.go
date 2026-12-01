package simulation

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveMailpitURL(t *testing.T) {
	assert.Equal(t, "http://dev.mail.oci.local", ResolveMailpitURL("", "https://dev.api.oci.local"))
	assert.Equal(t, "http://mail.oci.local", ResolveMailpitURL("", "https://api.oci.local"))
	assert.Equal(t, "http://custom:8025", ResolveMailpitURL("http://custom:8025/", "https://dev.api.oci.local"))
	assert.Equal(t, "", ResolveMailpitURL("", "http://localhost:8081"))
}

func TestClient_QueryMailpitMessages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/search", r.URL.Path)
		assert.Equal(t, "to:chloe@oci.local", r.URL.Query().Get("query"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"messages":[{"ID":"msg-1","Subject":"OCI Trade Confirmation: BUY NVDA","Snippet":"Your BUY order (ord-1) for 50.0000 shares of NVDA","To":[{"Address":"chloe@oci.local"}]}]}`))
	}))
	defer srv.Close()

	c, err := NewClient(&Config{
		EmployeeBFFURL: "http://localhost:8081",
		CustomerBFFURL: "http://localhost:8083",
		MailpitURL:     srv.URL,
	})
	require.NoError(t, err)

	msgs, err := c.QueryMailpitMessages(context.Background(), "to:chloe@oci.local")
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	assert.Equal(t, "msg-1", msgs[0].ID)
	assert.Contains(t, msgs[0].Subject, "Trade Confirmation")
}

func TestClient_WaitForNewMailpitMessage_IgnoresStaleAndUnrelated(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/search", r.URL.Path)
		calls++
		// The first polling round sees only the stale, pre-existing message.
		if calls == 1 {
			_, _ = w.Write([]byte(`{"messages":[{"ID":"msg-old","Subject":"OCI Trade Confirmation: BUY NVDA","Snippet":"Your BUY order (ord-999)","To":[{"Address":"chloe@oci.local"}]}]}`))
			return
		}
		// Later rounds also see an unrelated new mail to the same recipient
		// before the correlated one arrives.
		_, _ = w.Write([]byte(`{"messages":[
			{"ID":"msg-old","Subject":"OCI Trade Confirmation: BUY NVDA","Snippet":"Your BUY order (ord-999)","To":[{"Address":"chloe@oci.local"}]},
			{"ID":"msg-unrelated","Subject":"OCI ACH Transfer Settled","Snippet":"Your ACH transfer (x) for portfolio p has settled","To":[{"Address":"chloe@oci.local"}]},
			{"ID":"msg-new","Subject":"OCI Trade Confirmation: BUY NVDA","Snippet":"Your BUY order (ord-42) for 50.0000 shares of NVDA","To":[{"Address":"chloe@oci.local"}]}
		]}`))
	}))
	defer srv.Close()

	c, err := NewClient(&Config{
		EmployeeBFFURL: "http://localhost:8081",
		CustomerBFFURL: "http://localhost:8083",
		MailpitURL:     srv.URL,
	})
	require.NoError(t, err)

	known := map[string]struct{}{"msg-old": {}}
	msg, err := c.WaitForNewMailpitMessage(context.Background(), "to:chloe@oci.local", known, 3*time.Second,
		[]string{"OCI Trade Confirmation", "BUY NVDA"}, []string{"ord-42"})
	require.NoError(t, err)
	require.NotNil(t, msg)
	assert.Equal(t, "msg-new", msg.ID)

	// Without the order correlation the assertion must reject every message
	// it sees (the stale one is known, the others lack ord-missing).
	_, err = c.WaitForNewMailpitMessage(context.Background(), "to:chloe@oci.local", known, 1500*time.Millisecond,
		[]string{"OCI Trade Confirmation", "BUY NVDA"}, []string{"ord-missing"})
	require.Error(t, err)
}
