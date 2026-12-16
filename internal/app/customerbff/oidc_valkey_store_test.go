package customerbff

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// oidcMockValkey is a lightweight in-memory RESP server (same approach as
// pkg/session/valkey's mock) used to unit test the production Valkey-backed
// OIDC state/token store without a live Valkey instance.
type oidcMockValkey struct {
	listener net.Listener
	addr     string
	mu       sync.Mutex
	strings  map[string]string
	closed   bool
}

func startOIDCMockValkey(t testing.TB) *oidcMockValkey {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := &oidcMockValkey{listener: ln, addr: ln.Addr().String(), strings: make(map[string]string)}
	go s.serve()
	t.Cleanup(s.close)
	return s
}

func (s *oidcMockValkey) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	_ = s.listener.Close()
}

func (s *oidcMockValkey) serve() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		go s.handleConn(conn)
	}
}

func (s *oidcMockValkey) handleConn(conn net.Conn) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if line[0] != '*' {
			continue
		}
		numArgs, _ := strconv.Atoi(line[1:])
		args := make([]string, 0, numArgs)
		for i := 0; i < numArgs; i++ {
			lenLine, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			lenLine = strings.TrimSpace(lenLine)
			if len(lenLine) > 0 && lenLine[0] == '$' {
				argLen, _ := strconv.Atoi(lenLine[1:])
				if argLen >= 0 {
					buf := make([]byte, argLen)
					_, _ = io.ReadFull(reader, buf)
					_, _ = reader.ReadString('\n')
					args = append(args, string(buf))
					continue
				}
			}
			args = append(args, "")
		}
		if len(args) == 0 {
			continue
		}
		cmd := strings.ToUpper(args[0])
		s.mu.Lock()
		switch cmd {
		case "HELLO":
			conn.Write([]byte("%7\r\n$6\r\nserver\r\n$5\r\nredis\r\n$7\r\nversion\r\n$5\r\n7.2.4\r\n$5\r\nproto\r\n:3\r\n$2\r\nid\r\n:1\r\n$4\r\nmode\r\n$10\r\nstandalone\r\n$4\r\nrole\r\n$6\r\nmaster\r\n$7\r\nmodules\r\n*0\r\n"))
		case "PING":
			conn.Write([]byte("+PONG\r\n"))
		case "SET":
			if len(args) >= 3 {
				s.strings[args[1]] = args[2]
			}
			conn.Write([]byte("+OK\r\n"))
		case "GET":
			if len(args) >= 2 {
				if val, ok := s.strings[args[1]]; ok {
					fmt.Fprintf(conn, "$%d\r\n%s\r\n", len(val), val)
				} else {
					conn.Write([]byte("$-1\r\n"))
				}
			}
		case "GETDEL":
			if len(args) >= 2 {
				if val, ok := s.strings[args[1]]; ok {
					delete(s.strings, args[1])
					fmt.Fprintf(conn, "$%d\r\n%s\r\n", len(val), val)
				} else {
					conn.Write([]byte("$-1\r\n"))
				}
			}
		case "DEL":
			count := 0
			for _, k := range args[1:] {
				if _, ok := s.strings[k]; ok {
					delete(s.strings, k)
					count++
				}
			}
			fmt.Fprintf(conn, ":%d\r\n", count)
		default:
			conn.Write([]byte("+OK\r\n"))
		}
		s.mu.Unlock()
	}
}

func TestValkeyOIDCStoreStateAndTokensWithMockValkey(t *testing.T) {
	srv := startOIDCMockValkey(t)
	states := NewValkeyOIDCStore(srv.addr, "", 0, nil)
	tokens := NewValkeyOIDCStore(srv.addr, "", 0, nil)
	require.IsType(t, &valkeyOIDCStore{}, states, "reachable Valkey must produce the production store")
	require.IsType(t, &valkeyOIDCStore{}, tokens)

	ctx := context.Background()

	// State binding round trip with one-time consumption semantics.
	binding := &oidcStateBinding{CodeVerifier: "verifier-abc", RedirectURI: "https://customer.oci.local" + oidcCallbackPath}
	require.NoError(t, states.SaveState(ctx, "state-1", binding, oidcStateTTL))
	got, ok := states.ConsumeState(ctx, "state-1")
	require.True(t, ok)
	assert.Equal(t, binding.CodeVerifier, got.CodeVerifier)
	assert.Equal(t, binding.RedirectURI, got.RedirectURI)
	_, ok = states.ConsumeState(ctx, "state-1")
	assert.False(t, ok, "OIDC state must be consumable exactly once (replay protection)")

	// Unknown state is rejected.
	_, ok = states.ConsumeState(ctx, "never-saved")
	assert.False(t, ok)

	// Token bundle round trip keyed by session id.
	bundle := &oidcTokenBundle{
		Subject:      "zitadel-sub-1",
		Email:        "arthur@oci.local",
		Name:         "Arthur Pendelton",
		Username:     "018e0000-0000-7000-8000-000000000099",
		AccessToken:  "server-side-access-token",
		IDToken:      "server-side-id-token",
		RefreshToken: "server-side-refresh-token",
		TokenType:    "Bearer",
		ExpiresAt:    time.Now().Add(time.Hour),
	}
	require.NoError(t, tokens.SaveTokens(ctx, "sess-1", bundle, oidcTokenTTL))
	stored, ok := tokens.Tokens(ctx, "sess-1")
	require.True(t, ok)
	assert.Equal(t, bundle.AccessToken, stored.AccessToken)
	assert.Equal(t, bundle.IDToken, stored.IDToken)
	assert.Equal(t, bundle.RefreshToken, stored.RefreshToken)
	assert.Equal(t, bundle.Username, stored.Username)

	// Deletion removes the bundle (logout path).
	tokens.DeleteTokens(ctx, "sess-1")
	_, ok = tokens.Tokens(ctx, "sess-1")
	assert.False(t, ok)
}

func TestValkeyOIDCStoreConcurrentStateConsumption(t *testing.T) {
	srv := startOIDCMockValkey(t)
	states := NewValkeyOIDCStore(srv.addr, "", 0, nil)
	require.IsType(t, &valkeyOIDCStore{}, states)

	ctx := context.Background()
	binding := &oidcStateBinding{CodeVerifier: "verifier-race", RedirectURI: "https://customer.oci.local" + oidcCallbackPath}
	require.NoError(t, states.SaveState(ctx, "state-race", binding, oidcStateTTL))

	// Simultaneous callbacks racing on the same state: exactly one consumer
	// must win, so a captured state can never be redeemed twice.
	const racers = 16
	var wg sync.WaitGroup
	var winners int32
	start := make(chan struct{})
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, ok := states.ConsumeState(ctx, "state-race"); ok {
				atomic.AddInt32(&winners, 1)
			}
		}()
	}
	close(start)
	wg.Wait()

	assert.Equal(t, int32(1), atomic.LoadInt32(&winners), "state must be consumable exactly once under concurrency")
}

func TestNewValkeyOIDCStoreFallsBackToMemory(t *testing.T) {
	// Empty address: documented local-development fallback.
	store := NewValkeyOIDCStore("", "", 0, nil)
	require.IsType(t, &memoryOIDCStore{}, store)

	// Unreachable address: the ping fails and the store degrades to memory
	// instead of breaking BFF startup (mirrors the session store behavior).
	store = NewValkeyOIDCStore("127.0.0.1:1", "", 0, nil)
	require.IsType(t, &memoryOIDCStore{}, store)
}

func TestOIDCCallbackWithValkeyStoresExposesNoTokens(t *testing.T) {
	f := newFakeZitadel(t)
	bff, mux, _, _ := setupOIDCTestBFF(t, f.server.URL)

	srv := startOIDCMockValkey(t)
	valkeyStates := NewValkeyOIDCStore(srv.addr, "", 0, nil)
	valkeyTokens := NewValkeyOIDCStore(srv.addr, "", 0, nil)
	require.IsType(t, &valkeyOIDCStore{}, valkeyStates)
	bff.SetOIDCStores(valkeyStates, valkeyTokens)

	state, _, _ := runLoginHandshake(t, mux)
	req := httptest.NewRequest(http.MethodGet, oidcCallbackPath+"?"+url.Values{
		"code":  {"fake-auth-code"},
		"state": {state},
	}.Encode(), nil)
	req.AddCookie(oidcBindingCookie(state))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	require.Equal(t, http.StatusFound, rec.Code, "body: %s", rec.Body.String())

	// Zero JWTs / tokens exposed to the browser: no cookie, response header,
	// or body byte carries the ZITADEL-issued tokens.
	secretValues := []string{"fake-access-token", "fake-refresh-token", "eyJhbGciOiJSUzI1NiJ9"}
	for _, c := range rec.Result().Cookies() {
		for _, secret := range secretValues {
			assert.NotContains(t, c.Value, secret, "cookie %s must never carry an IdP token", c.Name)
		}
	}
	for name, values := range rec.Header() {
		for _, v := range values {
			for _, secret := range secretValues {
				assert.NotContains(t, v, secret, "response header %s must never carry an IdP token", name)
			}
		}
	}
	for _, secret := range secretValues {
		assert.NotContains(t, rec.Body.String(), secret, "redirect body must never carry an IdP token")
	}

	// The tokens live exclusively in the Valkey-backed store, keyed by the
	// opaque session id, and the flow state is consumed exactly once.
	var sessionCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "__Host-customer-session" {
			sessionCookie = c
		}
	}
	require.NotNil(t, sessionCookie)
	bundle, ok := valkeyTokens.Tokens(context.Background(), sessionCookie.Value)
	require.True(t, ok, "token bundle must be persisted in the Valkey store")
	assert.Equal(t, "fake-access-token", bundle.AccessToken)
	assert.Equal(t, f.expectedSub, bundle.Subject)
	_, ok = valkeyStates.ConsumeState(context.Background(), state)
	assert.False(t, ok, "state must be single-use in the Valkey store")
}
