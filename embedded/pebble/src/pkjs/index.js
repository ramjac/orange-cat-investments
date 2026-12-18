/**
 * index.js - PebbleKit JS (Phone-side) Gateway Bridge for OCI On-Call Watch App
 */

import {
  AlertDeduper,
  SendQueue,
  buildConfigDataUrl,
  loadSettings,
  parseAckPayload,
  saveSettings,
  toWatchMessage,
} from './bridge.js';

let settings = loadSettings(typeof localStorage !== 'undefined' ? localStorage : null);
const deduper = new AlertDeduper();
const sendQueue = new SendQueue(
  (msg, onOk, onErr) => {
    Pebble.sendAppMessage(msg, onOk, onErr);
  },
  {
    onDelivered(msg) {
      deduper.markSent(msg.TICKET_ID);
      console.log('[PKJS] Sent alert AppMessage to watch:', msg.TICKET_ID);
    },
    onDropped(msg, err) {
      console.error('[PKJS] Dropped alert AppMessage after retries:', msg.TICKET_ID, err);
    },
  }
);

function applyAuthHeaders(xhr) {
  if (settings.authToken) {
    xhr.setRequestHeader('Authorization', 'Bearer ' + settings.authToken);
    xhr.setRequestHeader('X-Pebble-Token', settings.authToken);
  }
}

function fetchAlerts() {
  const xhr = new XMLHttpRequest();
  xhr.open('GET', settings.proxyUrl + '/ops/pebble/alerts', true);
  applyAuthHeaders(xhr);
  xhr.onload = function () {
    if (xhr.status === 200) {
      try {
        const alerts = JSON.parse(xhr.responseText);
        if (Array.isArray(alerts) && alerts.length > 0) {
          alerts.forEach((alert) => {
            const msg = toWatchMessage(alert);
            if (msg && deduper.shouldSend(msg.TICKET_ID)) {
              sendQueue.enqueue(msg);
            }
          });
        }
      } catch (e) {
        console.error('[PKJS] Error parsing alert JSON response:', e);
      }
    }
  };
  xhr.send();
}

Pebble.addEventListener('ready', function () {
  settings = loadSettings(typeof localStorage !== 'undefined' ? localStorage : null);
  console.log('[PKJS] PebbleKit JS bridge ready:', settings.proxyUrl);
  fetchAlerts();
  setInterval(fetchAlerts, 15000);
});

Pebble.addEventListener('showConfiguration', function () {
  Pebble.openURL(buildConfigDataUrl(settings));
});

Pebble.addEventListener('webviewclosed', function (e) {
  if (!e || !e.response) return;
  try {
    const parsed = JSON.parse(decodeURIComponent(e.response));
    settings = saveSettings(typeof localStorage !== 'undefined' ? localStorage : null, parsed);
    console.log('[PKJS] Updated gateway settings:', settings.proxyUrl);
    fetchAlerts();
  } catch (err) {
    console.error('[PKJS] Failed to parse configuration response:', err);
  }
});

Pebble.addEventListener('appmessage', function (e) {
  const ack = parseAckPayload(e && e.payload);
  if (!ack) return;

  const xhr = new XMLHttpRequest();
  xhr.open('POST', settings.proxyUrl + '/ops/pebble/ack', true);
  xhr.setRequestHeader('Content-Type', 'application/json');
  applyAuthHeaders(xhr);
  xhr.onload = function () {
    if (xhr.status >= 200 && xhr.status < 300) {
      deduper.clear(ack.ticketId);
      console.log('[PKJS] Acknowledged ticket:', ack.ticketId);
    } else {
      console.error('[PKJS] ACK request failed:', xhr.status);
    }
  };
  xhr.send(JSON.stringify({
    ticket_id: ack.ticketId,
    acknowledged_by: settings.operatorId,
    button_id: ack.buttonId,
  }));
});
