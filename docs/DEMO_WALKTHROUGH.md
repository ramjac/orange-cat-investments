# Live Demo & Hardware Walkthrough (`7.61`)

> **Target Environments:** Use **`oci-core`** (`*.oci.local`) for polished executive/customer showcase walkthroughs, or **`oci-dev`** (`dev.*.oci.local`) for hands-on testing, chaos drills, and destructive mutations. Never run the load generator or Playwright destructive specs against `oci-core`.

This guide walks presenters and engineers through preparing a laptop/workstation, mobile devices (iOS & Android), and a physical Pebble watch for a live end-to-end demonstration of **Orange Cat Investments (OCI)** behind Envoy Gateway HTTPS.

---

## 1. Architecture & Gateway Quick Reference

All browser, mobile, and wearable HTTPS traffic enters the cluster through the Envoy Gateway API listener (`oci-edge-gateway` in `oci-core`) terminating TLS with the internal OCI LAN Root CA ([`k8s/ha/lan/tls/oci-lan-root-ca.crt`](../k8s/ha/lan/tls/oci-lan-root-ca.crt)):

| Surface | `oci-core` (Demo / Prod) | `oci-dev` (Staging / E2E) | Auth / Edge Control |
| :--- | :--- | :--- | :--- |
| Marketing Site | `https://oci.local` | `https://dev.oci.local` | Public Hugo SPA |
| Customer Portal & BFF | `https://customer.oci.local` | `https://dev.customer.oci.local` | ZITADEL OIDC (`__Host-customer-session`) + Coraza WAF |
| Employee Portal & BFF | `https://employee.oci.local` | `https://dev.employee.oci.local` | Forgejo OAuth2 (`__Host-employee-session`) + Coraza WAF |
| Customer IdP (ZITADEL) | `https://auth.oci.local` | `https://dev.auth.oci.local` | OIDC Authorization Code + PKCE |
| Pebble Watch Gateway | `https://pebble-proxy.oci.local` | `https://dev.pebble-proxy.oci.local` | `PEBBLE_GATEWAY_TOKEN` Bearer Auth + CSRF bypass only for authenticated hardware API |
| Unified API Hostname | `https://api.oci.local` | `https://dev.api.oci.local` | Routes `/api/v1/customer/*` $\rightarrow$ Customer BFF, all else $\rightarrow$ Employee BFF |
| Observability & Probes | `https://grafana.oci.local`, `https://status.oci.local` | Same cluster observability stack | Grafana Dashboards & Gatus (`monitoring` namespace) |
| Internal COTS Suite | `https://forgejo.oci.local`, `https://nextcloud.oci.local`, `https://hr.oci.local`, `https://snipeit.oci.local` | Shared COTS (`oci-internal`) | Forgejo, Nextcloud, Frappe HR, Snipe-IT |

* **Standard port vs. NodePort:** On LAN setups with MetalLB / `kube-vip` / `hostPort: 443`, use `--port 443` (default). On direct test-cluster NodePort access (for example `192.168.1.246`), use `--port 32061`.

---

## 2. Workstation Bootstrap (`setup-demo-workstation.sh`)

Run [`scripts/setup-demo-workstation.sh`](../scripts/setup-demo-workstation.sh) before the demo to verify CA trust, NSS Chrome/Chromium certificates, `/etc/hosts` entries, and live HTTPS health across Envoy Gateway:

```bash
# 1. Non-mutating pre-flight check (checks cert expiry, trust store, /etc/hosts, and probes oci-core):
./scripts/setup-demo-workstation.sh --check-only --ip 192.168.1.246 --port 32061

# 2. Full workstation configuration (installs LAN Root CA + Chromium NSS DB + /etc/hosts block, then probes):
./scripts/setup-demo-workstation.sh --ip 192.168.1.246 --port 443 --env core

# 3. Optional: also add dev.*.oci.local mappings when demonstrating staging/E2E:
./scripts/setup-demo-workstation.sh --ip 192.168.1.246 --port 443 --env dev
```

Wait for all `8/8` read-only HTTPS probes (`oci.local`, `customer.oci.local`, `employee.oci.local`, `api.oci.local`, `customer-bff.oci.local`, `employee-bff.oci.local`, `pebble-proxy.oci.local`, `auth.oci.local`) to return `HTTP 200` before opening a browser.

For manual multi-OS CA trust details or LAN split-horizon DNS (`dnsmasq` / router DHCP), see:
* [Employee Device CA Trust Store Guide](../k8s/ha/lan/tls/client-ca-trust-installation.md)
* [LAN Split-Horizon DNS Guide](../k8s/ha/lan/dns/dns-setup-guide.md)

---

## 3. Mobile Device Setup (iOS & Android + Flutter Field App)

The offline-first Flutter field maintenance app (`mobile/flutter_app`) embeds the OCI LAN Root CA ([`mobile/flutter_app/lib/certs/oci_lan_root_ca.dart`](../mobile/flutter_app/lib/certs/oci_lan_root_ca.dart)) via [`OciTlsClient`](../mobile/flutter_app/lib/services/tls_client.dart), authenticates via Forgejo credentials (`employee-bff`), persists the opaque session and `X-CSRF-Token` cleanly, and queues offline SQLite maintenance logs until connectivity returns.

### Step-by-Step Phone Preparation
1. **LAN DNS or Host Routing on Phone:**
   * Ensure the phone is connected to the demo Wi-Fi where router/LAN DNS resolves `*.oci.local` (or `dev.*.oci.local`) to the Envoy Gateway IP (`192.168.1.246`), per [LAN Split-Horizon DNS Guide](../k8s/ha/lan/dns/dns-setup-guide.md).
2. **Trust the OCI LAN Root CA (needed for mobile browsers and captive WebViews):**
   * Copy [`k8s/ha/lan/tls/oci-lan-root-ca.crt`](../k8s/ha/lan/tls/oci-lan-root-ca.crt) to the handset (AirDrop / local HTTP share / USB).
   * **iOS:** Install the downloaded configuration profile under **Settings $\rightarrow$ General $\rightarrow$ VPN & Device Management**, then enable full trust under **Settings $\rightarrow$ General $\rightarrow$ About $\rightarrow$ Certificate Trust Settings**.
   * **Android:** Install as a **CA certificate** under **Settings $\rightarrow$ Security $\rightarrow$ Encryption & credentials $\rightarrow$ Install a certificate $\rightarrow$ CA certificate**.
3. **Configure Flutter Field App Endpoint & Sign In:**
   * Open the Flutter Field Maintenance app.
   * Tap the **Settings** (gear) icon to configure the target Employee BFF HTTPS base URL (e.g., `https://employee.oci.local` for `oci-core`, or `https://dev.employee.oci.local:32061` for NodePort staging) and confirm strict TLS verification with the bundled OCI LAN Root CA.
   * Log in with a technician/caretaker Forgejo account (e.g., `alice_ops` / `frank_ops` / `carol_care`) and verify the session indicator shows **Authenticated**.

---

## 4. Physical Pebble Watch Setup & Overhead Camera Framing

The Pebble companion JavaScript runtime ([`embedded/pebble/src/embeddedjs/main.js`](../embedded/pebble/src/embeddedjs/main.js)) polls `pebble-proxy` for `pending` IT/safety incidents using `PEBBLE_GATEWAY_TOKEN` (`Authorization: Bearer <token>`) and dispatches one-press acknowledgements (`button_id: 1` for ACKNOWLEDGE, `2` for ESCALATE) that update `ops.it_tickets` via `internal-bll`.

> [!NOTE]
> The low-level C native display scaffold ([`embedded/pebble/src/c/mdbl.c`](../embedded/pebble/src/c/mdbl.c)) intentionally retains its hardware-porting `TODO` stub; the live demo showcase runs through the Pebble / Rebble Android or iOS companion bridge executing PebbleKit JS (`main.js`).

### Hardware & Camera Checklist
1. **Companion App & Bluetooth Pairing:**
   * Pair the physical Pebble watch with the demo phone running the Pebble / Rebble companion app and confirm Bluetooth status shows **Connected**.
2. **PebbleKit JS Proxy Settings:**
   * In the watchapp settings screen on the phone, set:
     * `PEBBLE_PROXY_URL` $\rightarrow$ `https://pebble-proxy.oci.local` (or `https://dev.pebble-proxy.oci.local:32061`)
     * `PEBBLE_GATEWAY_TOKEN` $\rightarrow$ the provisioned bearer token from OpenBao (`secret/oci-core/config` or `secret/oci-dev/config`)
3. **Overhead Desk Camera Framing:**
   * Place the watch on a dark matte desk mat next to the presenter laptop with a fixed overhead mount / gooseneck webcam (1080p, manual focus locked ~25–35 cm above the wrist/stand) angled slightly off-axis to eliminate screen glare.
   * Keep the watch backlight set to **Always On (High)** during the 3-minute Incident Act so the audience clearly sees the alert card and ACK confirmation flash on screen while pressing the upper-right **Select / ACK** hardware button.

---

## 5. Five-Act Scripted Live Demo Runbook (12–15 Minutes)

### Act 1 — Public Brand & Customer Portfolio (ZITADEL OIDC, Trading & WebRTC) — *3 min*
1. Open `https://oci.local` to introduce the Hugo marketing portal and OCI feline-backed asset thesis.
2. Navigate to `https://customer.oci.local` and click **Sign In** (redirects to `https://auth.oci.local` ZITADEL OIDC). Authenticate as `chloe.investor` (opaque `__Host-customer-session` cookie issued at the BFF; zero JWTs in browser storage).
3. Show live portfolio valuation (`*_usd` balances), active holdings, WebRTC habitat stream connectivity via `coturn`, and submit a limit/market trade order in the trading terminal.
4. Highlight that pre-trade OPA authorization and portfolio ownership checks pass server-side while Coraza WAF protects every route.

### Act 2 — Internal Corporate Operations (Forgejo OAuth2 & Caretaker Workflows) — *3 min*
1. Open `https://employee.oci.local` in a separate browser profile and log in via Forgejo OAuth2 (`carol_care` or `dr_elena`).
2. Show the daily feline care schedule (`facilities` domain), leave request & Frappe HR sync (`posting_date` and staff UUID resolution), and trigger/inspect a veterinary Care Directive or Emergency Medical Hold.
3. Emphasize tier isolation: `employee-bff` never touches PostgreSQL or Domain APIs directly; every mutation flows BFF $\rightarrow$ `internal-bll` $\rightarrow$ gRPC mTLS (SPIFFE SVID) $\rightarrow$ Domain API + Outbox.

### Act 3 — Real-Time Safety Incident + Pebble Watch Hardware ACK — *3 min*
1. From the Employee Portal (authenticated as `alice_ops` or `carol_care`), file a feline safety incident with `Severity: High`.
2. Immediately highlight two asynchronous fan-out paths:
   * Open SSE banners in the Employee Portal stream the incident live (`GET /api/v1/workforce/incidents/stream`).
   * Cut to the **overhead desk camera** on the Pebble watch as `pebble-proxy` surfaces the pending `category="habitat"`, `source="system"` ticket.
3. Press **ACK (`button_id: 1`)** on the physical Pebble watch and watch the ticket transition to `acknowledged` in both the Pebble screen and the Operations Incident table.

### Act 4 — Field Technician Offline-First Mobile Sync (Flutter App) — *2 min*
1. Switch the demo phone to **Airplane Mode** (or disable Wi-Fi).
2. In the Flutter field app (logged in as `frank_ops` or `alice_ops`), fill out a habitat maintenance log entry and submit — point out the local SQLite **Pending Sync** badge (`offline queue`).
3. Re-enable Wi-Fi and tap **Sync Now** (or let connectivity listener trigger): `SyncEngine` replays queued mutations with `X-CSRF-Token` over `OciTlsClient` (`OciLanRootCA`) into `employee-bff` $\rightarrow$ `internal-bll` $\rightarrow$ `facilities-api`.

### Act 5 — Observability, Supply Chain & Automated E2E Verification — *3 min*
1. Open `https://grafana.oci.local` and `https://status.oci.local` (Gatus) to show live Red/Golden signals, Coraza WAF metrics, PostgreSQL/Valkey health, and SLO probes.
2. Wrap up in a terminal showing the automated quality gates documented in [Platform Simulator Guide](../simulation/README.md) and `e2e/`:
   * End-to-end Playwright suite (9 specs covering OIDC, trading, medical hold, SSE, COTS, WAF/CSRF, and Pebble roundtrip)
   * 13-persona strict-TLS simulator over Envoy HTTPS (`--ca-cert k8s/ha/lan/tls/oci-lan-root-ca.crt`)

---

## 6. Troubleshooting & Pre-Demo Reset Checklist

| Symptom | Likely Cause | Fix |
| :--- | :--- | :--- |
| Browser shows `ERR_CERT_AUTHORITY_INVALID` on `*.oci.local` | LAN Root CA not trusted by Chromium NSS DB / OS store | Run `./scripts/setup-demo-workstation.sh` without `--check-only` (or re-import `oci-lan-root-ca.crt` in `certutil` / iOS Certificate Trust Settings) |
| Curl / Playwright works via `--resolve` but browser hits DNS error | `/etc/hosts` or LAN `dnsmasq` lacks `*.oci.local` mappings | Re-run `./scripts/setup-demo-workstation.sh --ip <gateway-ip>` |
| Pebble watch polls return `HTTP 401 Unauthorized` | Missing or stale `PEBBLE_GATEWAY_TOKEN` | Read active token from OpenBao (`secret/oci-core/config` or `secret/oci-dev/config`) and update watchapp settings |
| Flutter login succeeds but maintenance submit returns `HTTP 403` | Expired CSRF token after BFF restart / Valkey flush | Tap **Logout $\rightarrow$ Sign In** in the Flutter app to refresh session cookie + `X-CSRF-Token` |
| ZITADEL OIDC callback loops back to login page | Virtual `Host` header mismatch or `auth.oci.local` not in `/etc/hosts` | Ensure `auth.oci.local` (or `dev.auth.oci.local`) points to the same Envoy Gateway IP as `customer.oci.local` |

### 10-Minute Pre-Demo Sanity Check
```bash
./scripts/setup-demo-workstation.sh --check-only --ip 192.168.1.246 --port 32061
./scripts/check-markdown-links.sh
```
