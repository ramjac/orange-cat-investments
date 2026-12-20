/**
 * bridge.js - Pure, unit-testable PKJS companion bridge helpers for OCI Pebble Watch App.
 */

export const DEFAULT_PROXY_URL = 'https://pebble-proxy.oci.local';
export const DEFAULT_OPERATOR_ID = 'oncall_watch';
export const SETTINGS_STORAGE_KEY = 'oci_pebble_settings_v1';

export const CMD_ALERT = 1;
export const CMD_ACK_CONFIRM = 2;

export function normalizeProxyUrl(url) {
  if (typeof url !== 'string') return DEFAULT_PROXY_URL;
  const trimmed = url.trim().replace(/\/+$/, '');
  return trimmed || DEFAULT_PROXY_URL;
}

/**
 * Converts a pebble-proxy alert object (with either numeric string-keyed
 * `app_message_dict` or top-level alert fields) into a named-key AppMessage
 * payload with integer CMD=1 compatible with both Pebble SDK and alertCore.js.
 */
export function toWatchMessage(alert) {
  if (!alert || typeof alert !== 'object') return null;
  const dict = alert.app_message_dict && typeof alert.app_message_dict === 'object'
    ? alert.app_message_dict
    : {};

  const ticketId = String(
    alert.ticket_id ?? dict.TICKET_ID ?? dict['1'] ?? ''
  ).trim();
  if (!ticketId) return null;

  const title = String(alert.title ?? dict.TITLE ?? dict['2'] ?? 'OCI Alert').slice(0, 64);
  const body = String(alert.body ?? alert.description ?? dict.BODY ?? dict['3'] ?? '').slice(0, 256);
  const priority = String(alert.priority ?? dict.PRIORITY ?? dict['4'] ?? 'HIGH').slice(0, 24);
  const author = String(alert.author ?? dict.AUTHOR ?? dict['5'] ?? 'oci-ops').slice(0, 48);
  const timestamp = String(
    alert.created_at ?? alert.timestamp ?? dict.TIMESTAMP ?? dict['6'] ?? new Date().toISOString()
  ).slice(0, 40);

  return {
    CMD: CMD_ALERT,
    TICKET_ID: ticketId,
    TITLE: title,
    BODY: body,
    PRIORITY: priority,
    AUTHOR: author,
    TIMESTAMP: timestamp,
  };
}

/**
 * Tracks delivered alert ticket IDs so periodic polling does not re-send and
 * repeatedly vibrate the watch for already-delivered alerts.
 */
export class AlertDeduper {
  constructor(maxEntries = 200) {
    this.maxEntries = maxEntries;
    this.seen = new Set();
  }

  shouldSend(ticketId) {
    if (!ticketId) return false;
    return !this.seen.has(String(ticketId));
  }

  markSent(ticketId) {
    if (!ticketId) return;
    const key = String(ticketId);
    if (this.seen.size >= this.maxEntries && !this.seen.has(key)) {
      const oldest = this.seen.values().next().value;
      if (oldest !== undefined) this.seen.delete(oldest);
    }
    this.seen.add(key);
  }

  clear(ticketId) {
    if (!ticketId) return;
    this.seen.delete(String(ticketId));
  }
}

/**
 * Serializes Bluetooth AppMessage sends so only one sendAppMessage call is
 * in flight at a time (preventing APP_MSG_BUSY drops), with bounded retries.
 */
export class SendQueue {
  constructor(sendFn, { maxRetries = 2, onDelivered, onDropped } = {}) {
    this.sendFn = sendFn;
    this.maxRetries = maxRetries;
    this.onDelivered = onDelivered;
    this.onDropped = onDropped;
    this.queue = [];
    this.inFlight = false;
  }

  enqueue(msg) {
    if (!msg) return;
    this.queue.push({ msg, attempts: 0 });
    this._drain();
  }

  _drain() {
    if (this.inFlight || this.queue.length === 0) return;
    this.inFlight = true;
    const item = this.queue.shift();
    item.attempts += 1;

    this.sendFn(
      item.msg,
      () => {
        this.inFlight = false;
        if (this.onDelivered) this.onDelivered(item.msg);
        this._drain();
      },
      (err) => {
        this.inFlight = false;
        if (item.attempts <= this.maxRetries) {
          this.queue.unshift(item);
        } else if (this.onDropped) {
          this.onDropped(item.msg, err);
        }
        this._drain();
      }
    );
  }
}

/**
 * Parses an incoming watch ACK AppMessage payload supporting both named keys
 * (CMD / TICKET_ID) and numeric string keys ("0" / "1").
 */
export function parseAckPayload(payload) {
  if (!payload || typeof payload !== 'object') return null;
  const rawCmd = payload.CMD ?? payload['0'];
  if (Number(rawCmd) !== CMD_ACK_CONFIRM) return null;

  const ticketId = String(payload.TICKET_ID ?? payload['1'] ?? '').trim();
  if (!ticketId) return null;

  const buttonId = Number(payload.BUTTON_ID ?? payload.button_id ?? 1) || 1;
  return { ticketId, buttonId };
}

export function loadSettings(storage) {
  const defaults = {
    proxyUrl: DEFAULT_PROXY_URL,
    operatorId: DEFAULT_OPERATOR_ID,
    authToken: '',
  };
  if (!storage || typeof storage.getItem !== 'function') return defaults;
  try {
    const raw = storage.getItem(SETTINGS_STORAGE_KEY);
    if (!raw) return defaults;
    const parsed = JSON.parse(raw);
    return {
      proxyUrl: normalizeProxyUrl(parsed.proxyUrl),
      operatorId: String(parsed.operatorId || '').trim() || DEFAULT_OPERATOR_ID,
      authToken: String(parsed.authToken || '').trim(),
    };
  } catch {
    return defaults;
  }
}

export function saveSettings(storage, raw) {
  const normalized = {
    proxyUrl: normalizeProxyUrl(raw?.proxyUrl),
    operatorId: String(raw?.operatorId || '').trim() || DEFAULT_OPERATOR_ID,
    authToken: String(raw?.authToken || '').trim(),
  };
  if (storage && typeof storage.setItem === 'function') {
    storage.setItem(SETTINGS_STORAGE_KEY, JSON.stringify(normalized));
  }
  return normalized;
}

/**
 * Builds a self-contained data:text/html configuration page so watchapp
 * settings work completely offline on an isolated LAN Wi-Fi network.
 */
export function buildConfigDataUrl(settings) {
  const current = {
    proxyUrl: normalizeProxyUrl(settings?.proxyUrl),
    operatorId: String(settings?.operatorId || '').trim() || DEFAULT_OPERATOR_ID,
    authToken: String(settings?.authToken || '').trim(),
  };
  const esc = (s) =>
    String(s)
      .replace(/&/g, '&amp;')
      .replace(/"/g, '&quot;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;');
  const html = `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>OCI Alerts Settings</title></head><body style="font-family:sans-serif;padding:16px"><h2>OCI On-Call Alerts</h2><label>Gateway URL<br><input id="u" style="width:100%" value="${esc(current.proxyUrl)}"></label><br><br><label>Operator ID<br><input id="o" style="width:100%" value="${esc(current.operatorId)}"></label><br><br><label>Auth Token (Optional)<br><input id="t" type="password" style="width:100%" value="${esc(current.authToken)}"></label><br><br><button id="s">Save</button><script>document.getElementById('s').onclick=function(){var cfg={proxyUrl:document.getElementById('u').value,operatorId:document.getElementById('o').value,authToken:document.getElementById('t').value};document.location='pebblejs://close#'+encodeURIComponent(JSON.stringify(cfg));};</script></body></html>`;
  return 'data:text/html;charset=utf-8,' + encodeURIComponent(html);
}
