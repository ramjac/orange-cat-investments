# Future Work

Open improvements identified during code review that were deliberately not
blocked on (non-critical, no confirmed data exposure or invariant violation).
Each item lists the problem, where it lives, and the intended fix so a
follow-up change can be made without re-investigating.

## Snipe-IT client: cap and redact upstream response bodies in errors

**Found in:** PR #283 review (`feat/7.54-employee-portal-auth-csrf-backtest`), 2026-12-16.

**Problem:** `pkg/cots/snipeit/client.go` embeds raw upstream response bodies
verbatim in returned error strings (e.g. `pkg/cots/snipeit/client.go:381`,
plus the same `io.ReadAll` + `%s` pattern at `:417`, `:453`, `:503`, `:544`),
and the HTTP reads are unbounded (`io.ReadAll(resp.Body)` with no
`io.LimitReader` cap). `checkEnvelope` (`:72`) likewise surfaces the provider's
`error` text as-is. Two consequences:

1. **CWE-532 adjacent:** Snipe-IT responses can include employee/user PII
   (names, email, notes). When callers log or propagate these errors, the
   PII can leak into logs and the audit trail.
2. **Unbounded error strings:** a large or pathological upstream body becomes
   a large error string passed through the saga and BLL layers.

**Intended fix:**

- Wrap every `io.ReadAll(resp.Body)` in `io.LimitReader` (a 1 MB cap matches
  the `forgejoMaxResponseBytes` convention used in
  `internal/app/employeebff/forgejo_oauth.go`).
- Truncate/redact the response body before embedding it in error strings
  (keep only a short, safe prefix or a status-only message), and avoid
  echoing full envelope error text verbatim.
- Apply the same treatment to the simulation mirror in
  `pkg/cots/sim/snipeit/client.go` if it shares the pattern.

**Status:** Open. The exposure path is live: `internal/saga/adapters.go:213`
wraps the raw Snipe-IT client error, and `internal/saga/saga.go:298` logs it
without redaction (CWE-532). No incident has been confirmed, but the
unredacted leak path exists; trusted-network placement is not the mitigation.
