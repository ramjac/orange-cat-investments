import test from 'node:test';
import assert from 'node:assert/strict';
import { AlertQueue } from '../embeddedjs/alertCore.js';
import {
  AlertDeduper,
  CMD_ALERT,
  DEFAULT_OPERATOR_ID,
  DEFAULT_PROXY_URL,
  SendQueue,
  buildConfigDataUrl,
  loadSettings,
  parseAckPayload,
  saveSettings,
  toWatchMessage,
} from './bridge.js';

test('toWatchMessage converts proxy string-keyed app_message_dict into AlertQueue-compatible payload', () => {
  const proxyAlert = {
    ticket_id: 'inc-pebble-001',
    app_message_dict: {
      '0': '1',
      '1': 'inc-pebble-001',
      '2': 'Core Switch Thermal Warning',
      '3': 'Rack temperature exceeded 70C in Zone Alpha',
      '4': 'CRITICAL',
      '5': 'incident-pipeline',
      '6': '2026-12-18T02:50:00Z',
    },
  };

  const msg = toWatchMessage(proxyAlert);
  assert.ok(msg);
  assert.strictEqual(msg.CMD, CMD_ALERT);
  assert.strictEqual(typeof msg.CMD, 'number');
  assert.strictEqual(msg.TICKET_ID, 'inc-pebble-001');
  assert.strictEqual(msg.TITLE, 'Core Switch Thermal Warning');

  // Round-trip into AlertQueue (previously dropped when CMD was string "1")
  const queue = new AlertQueue();
  const parsed = queue.processAppMessage(msg);
  assert.ok(parsed);
  assert.strictEqual(parsed.ticketId, 'inc-pebble-001');
  assert.strictEqual(queue.alerts.length, 1);
});

test('AlertDeduper prevents repeated deliveries for the same ticket_id', () => {
  const deduper = new AlertDeduper(2);
  assert.strictEqual(deduper.shouldSend('t-1'), true);
  deduper.markSent('t-1');
  assert.strictEqual(deduper.shouldSend('t-1'), false);

  deduper.markSent('t-2');
  deduper.markSent('t-3'); // evicts oldest t-1
  assert.strictEqual(deduper.shouldSend('t-1'), true);

  deduper.clear('t-2');
  assert.strictEqual(deduper.shouldSend('t-2'), true);
});

test('SendQueue serializes AppMessage sends and retries on NACK', () => {
  const inFlightCallbacks = [];
  const sentOrder = [];
  const delivered = [];
  let failOnce = true;

  const queue = new SendQueue(
    (msg, onOk, onErr) => {
      sentOrder.push(msg.TICKET_ID);
      inFlightCallbacks.push({ msg, onOk, onErr });
    },
    {
      maxRetries: 1,
      onDelivered: (msg) => delivered.push(msg.TICKET_ID),
    }
  );

  queue.enqueue({ TICKET_ID: 't-1' });
  queue.enqueue({ TICKET_ID: 't-2' });

  // Only one message may be in flight at a time
  assert.deepStrictEqual(sentOrder, ['t-1']);

  // NACK t-1 once -> retried before t-2 is sent
  if (failOnce) {
    failOnce = false;
    inFlightCallbacks.shift().onErr('APP_MSG_BUSY');
  }
  assert.deepStrictEqual(sentOrder, ['t-1', 't-1']);

  // Deliver retried t-1 -> drains t-2 next
  inFlightCallbacks.shift().onOk();
  assert.deepStrictEqual(delivered, ['t-1']);
  assert.deepStrictEqual(sentOrder, ['t-1', 't-1', 't-2']);

  inFlightCallbacks.shift().onOk();
  assert.deepStrictEqual(delivered, ['t-1', 't-2']);
});

test('parseAckPayload handles both named and numeric keys', () => {
  assert.deepStrictEqual(parseAckPayload({ CMD: 2, TICKET_ID: 't-100' }), {
    ticketId: 't-100',
    buttonId: 1,
  });
  assert.deepStrictEqual(parseAckPayload({ '0': '2', '1': 't-200', button_id: 2 }), {
    ticketId: 't-200',
    buttonId: 2,
  });
  assert.strictEqual(parseAckPayload({ CMD: 1, TICKET_ID: 't-300' }), null);
});

test('settings persistence and offline config page URL', () => {
  const mem = new Map();
  const storage = {
    getItem: (k) => (mem.has(k) ? mem.get(k) : null),
    setItem: (k, v) => mem.set(k, v),
  };

  assert.deepStrictEqual(loadSettings(storage), {
    proxyUrl: DEFAULT_PROXY_URL,
    operatorId: DEFAULT_OPERATOR_ID,
    authToken: '',
  });

  const saved = saveSettings(storage, {
    proxyUrl: 'https://dev.pebble-proxy.oci.local///',
    operatorId: 'oncall-eng-1',
    authToken: 'tok-xyz',
  });
  assert.strictEqual(saved.proxyUrl, 'https://dev.pebble-proxy.oci.local');
  assert.deepStrictEqual(loadSettings(storage), saved);

  const dataUrl = buildConfigDataUrl(saved);
  assert.ok(dataUrl.startsWith('data:text/html;charset=utf-8,'));
  const decoded = decodeURIComponent(dataUrl.slice('data:text/html;charset=utf-8,'.length));
  assert.ok(decoded.includes('https://dev.pebble-proxy.oci.local'));
  assert.ok(decoded.includes('pebblejs://close#'));
});
