package valkey

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// RateLimiter provides distributed sliding-window rate limiting.
type RateLimiter struct {
	client    *redis.Client
	logger    *slog.Logger
	mu        sync.Mutex
	memLimits map[string][]time.Time
}

// NewRateLimiter creates a RateLimiter backed by Valkey if client is non-nil,
// or falls back to an in-memory sliding window limiter.
func NewRateLimiter(client *redis.Client, logger *slog.Logger) *RateLimiter {
	if logger == nil {
		logger = slog.Default()
	}
	return &RateLimiter{
		client:    client,
		logger:    logger,
		memLimits: make(map[string][]time.Time),
	}
}

// NewRateLimiterWithAddr initializes a RateLimiter. If addr is empty or unpingable,
// it gracefully falls back to an in-memory sliding window limiter.
func NewRateLimiterWithAddr(addr, password string, db int, logger *slog.Logger) *RateLimiter {
	if logger == nil {
		logger = slog.Default()
	}
	if addr == "" {
		return NewRateLimiter(nil, logger)
	}

	client := redis.NewClient(&redis.Options{
		Addr:     addr,
		Password: password,
		DB:       db,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()

	if err := client.Ping(ctx).Err(); err != nil {
		logger.Warn("failed to ping Valkey for rate limiter at "+addr+", falling back to in-memory", "error", err)
		_ = client.Close()
		return NewRateLimiter(nil, logger)
	}

	return NewRateLimiter(client, logger)
}

var slidingWindowLuaScript = redis.NewScript(`
local key = KEYS[1]
local windowStartNano = ARGV[1]
local nowNano = ARGV[2]
local member = ARGV[3]
local limit = tonumber(ARGV[4])
local expireSec = tonumber(ARGV[5])

redis.call('ZREMRANGEBYSCORE', key, '0', windowStartNano)
local count = redis.call('ZCARD', key)

if count >= limit then
    local oldest = redis.call('ZRANGE', key, 0, 0, 'WITHSCORES')
    local oldestScore = '0'
    if #oldest >= 2 then
        oldestScore = tostring(oldest[2])
    end
    return {0, count, oldestScore}
end

redis.call('ZADD', key, nowNano, member)
redis.call('EXPIRE', key, expireSec)

return {1, count + 1, '0'}
`)

// Allow checks if the given key is allowed under limit within the specified window.
// Returns (allowed bool, remaining int, retryAfter time.Duration, err error).
func (rl *RateLimiter) Allow(ctx context.Context, key string, limit int, window time.Duration) (bool, int, time.Duration, error) {
	if rl.client == nil {
		return rl.allowMemory(key, limit, window)
	}

	redisKey := "ratelimit:" + key
	now := time.Now()
	nowNano := now.UnixNano()
	windowStartNano := now.Add(-window).UnixNano()
	expireSec := int64((window + time.Second).Seconds())
	if expireSec <= 0 {
		expireSec = 1
	}

	b := make([]byte, 4)
	_, _ = crand.Read(b)
	member := fmt.Sprintf("%d-%s", nowNano, hex.EncodeToString(b))

	// Execute pruning, counting, admission, and insertion atomically in Lua to prevent race conditions during bursts
	res, err := slidingWindowLuaScript.Run(ctx, rl.client, []string{redisKey},
		strconv.FormatInt(windowStartNano, 10),
		strconv.FormatInt(nowNano, 10),
		member,
		strconv.Itoa(limit),
		strconv.FormatInt(expireSec, 10),
	).Slice()

	if err != nil {
		rl.logger.Warn("valkey atomic rate limiter error, falling back to memory", "error", err)
		return rl.allowMemory(key, limit, window)
	}

	if len(res) < 3 {
		return rl.allowMemory(key, limit, window)
	}

	allowedInt, _ := res[0].(int64)
	countInt, _ := res[1].(int64)
	oldestScoreStr, _ := res[2].(string)

	if allowedInt == 0 {
		retryAfter := window
		if oldestScoreStr != "" && oldestScoreStr != "0" {
			if oldestScoreNano, parseErr := strconv.ParseInt(oldestScoreStr, 10, 64); parseErr == nil && oldestScoreNano > 0 {
				oldestTime := time.Unix(0, oldestScoreNano)
				retryAfter = time.Until(oldestTime.Add(window))
				if retryAfter < 0 {
					retryAfter = time.Second
				}
			}
		}
		return false, 0, retryAfter, nil
	}

	remaining := max(limit-int(countInt), 0)
	return true, remaining, 0, nil
}

func (rl *RateLimiter) allowMemory(key string, limit int, window time.Duration) (bool, int, time.Duration, error) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-window)

	timestamps := rl.memLimits[key]
	valid := make([]time.Time, 0, len(timestamps))
	for _, t := range timestamps {
		if t.After(cutoff) {
			valid = append(valid, t)
		}
	}

	if len(valid) >= limit {
		oldest := valid[0]
		retryAfter := time.Until(oldest.Add(window))
		if retryAfter < 0 {
			retryAfter = time.Second
		}
		rl.memLimits[key] = valid
		return false, 0, retryAfter, nil
	}

	valid = append(valid, now)
	rl.memLimits[key] = valid
	remaining := limit - len(valid)
	return true, remaining, 0, nil
}

// trustedProxyCIDRs returns the CIDR ranges treated as trusted forward
// proxies (Envoy Gateway and in-cluster hops). Private, loopback, and
// link-local ranges are trusted by default; TRUSTED_PROXY_CIDRS adds
// comma-separated CIDRs (or bare IPs) for the deployment's gateway ranges.
func trustedProxyCIDRs() []*net.IPNet {
	nets := []*net.IPNet{
		{IP: net.ParseIP("10.0.0.0"), Mask: net.CIDRMask(8, 32)},
		{IP: net.ParseIP("172.16.0.0"), Mask: net.CIDRMask(12, 32)},
		{IP: net.ParseIP("192.168.0.0"), Mask: net.CIDRMask(16, 32)},
		{IP: net.ParseIP("127.0.0.0"), Mask: net.CIDRMask(8, 32)},
		{IP: net.ParseIP("169.254.0.0"), Mask: net.CIDRMask(16, 32)},
		{IP: net.ParseIP("::1"), Mask: net.CIDRMask(128, 128)},
		{IP: net.ParseIP("fc00::"), Mask: net.CIDRMask(7, 128)},
		{IP: net.ParseIP("fe80::"), Mask: net.CIDRMask(10, 128)},
	}
	for _, entry := range strings.Split(os.Getenv("TRUSTED_PROXY_CIDRS"), ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if _, cidr, err := net.ParseCIDR(entry); err == nil {
			nets = append(nets, cidr)
			continue
		}
		if ip := net.ParseIP(entry); ip != nil {
			mask := net.CIDRMask(32, 32)
			if ip.To4() == nil {
				mask = net.CIDRMask(128, 128)
			}
			nets = append(nets, &net.IPNet{IP: ip, Mask: mask})
		}
	}
	return nets
}

func isTrustedProxy(ip net.IP, nets []*net.IPNet) bool {
	if ip == nil {
		return false
	}
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// ClientIP extracts the trusted client IP for rate-limit and idempotency
// keying. X-Forwarded-For is only consulted when the direct peer
// (RemoteAddr) is a trusted proxy, and then the rightmost untrusted hop is
// used: entries to the left of it may have been supplied by the client and
// must never influence the key. X-Real-IP and True-Client-IP are never
// trusted. When the peer is not a trusted proxy, RemoteAddr is returned
// and all forwarding headers are ignored.
func ClientIP(r *http.Request) string {
	peer := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		peer = host
	}
	peerIP := net.ParseIP(peer)
	if peerIP == nil || !isTrustedProxy(peerIP, trustedProxyCIDRs()) {
		return peer
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			hop := strings.TrimSpace(parts[i])
			if hop == "" {
				continue
			}
			if ip := net.ParseIP(hop); ip != nil && isTrustedProxy(ip, trustedProxyCIDRs()) {
				continue
			}
			return hop
		}
		if first := strings.TrimSpace(parts[0]); first != "" {
			return first
		}
	}
	return peer
}

// RateLimitEnabled reports whether HTTP rate limiting is enabled based on
// the RATE_LIMIT_ENABLED environment variable (defaults to true).
func RateLimitEnabled() bool {
	raw := strings.TrimSpace(strings.ToLower(os.Getenv("RATE_LIMIT_ENABLED")))
	switch raw {
	case "false", "0", "no", "off":
		return false
	default:
		return true
	}
}

// RateLimitMultiplier returns the integer multiplier applied to base rate limits
// from the RATE_LIMIT_MULTIPLIER environment variable (defaults to 1).
func RateLimitMultiplier() int {
	raw := strings.TrimSpace(os.Getenv("RATE_LIMIT_MULTIPLIER"))
	if raw == "" {
		return 1
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 1 {
		return 1
	}
	return v
}

// EffectiveRateLimit returns whether rate limiting is active and the effective
// request limit after applying RATE_LIMIT_ENABLED and RATE_LIMIT_MULTIPLIER.
func EffectiveRateLimit(baseLimit int) (bool, int) {
	if !RateLimitEnabled() {
		return false, 0
	}
	return true, baseLimit * RateLimitMultiplier()
}

// RateLimitMiddleware creates an HTTP middleware that throttles requests based on keyFunc.
func RateLimitMiddleware(limiter *RateLimiter, keyFunc func(r *http.Request) string, limit int, window time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			enabled, effectiveLimit := EffectiveRateLimit(limit)
			if limiter == nil || !enabled {
				next.ServeHTTP(w, r)
				return
			}

			key := keyFunc(r)
			allowed, remaining, retryAfter, err := limiter.Allow(r.Context(), key, effectiveLimit, window)
			if err != nil {
				// Fail open on rate limiter error to preserve service availability
				next.ServeHTTP(w, r)
				return
			}

			w.Header().Set("X-RateLimit-Limit", strconv.Itoa(effectiveLimit))
			w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(remaining))

			if !allowed {
				retrySec := int(retryAfter.Seconds())
				if retrySec <= 0 {
					retrySec = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(retrySec))
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":"rate limit exceeded, please retry later"}`))
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}
