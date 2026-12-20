import { describe, it, beforeEach, afterEach } from 'node:test';
import assert from 'node:assert/strict';
import main, {
  onAppMessageReceived,
  onSelectClicked,
  onUpClicked,
  onDownClicked,
  resetState,
  getCurrentState,
} from './main.js';

describe('EmbeddedJS main watch handlers', () => {
  let sentMessages = [];
  let listeners = {};
  let origPebble;

  beforeEach(() => {
    resetState();
    sentMessages = [];
    listeners = {};
    origPebble = globalThis.Pebble;
    globalThis.Pebble = {
      addEventListener(event, fn) {
        listeners[event] = fn;
      },
      sendAppMessage(msg, onOk) {
        sentMessages.push(msg);
        if (onOk) onOk();
      },
    };
  });

  afterEach(() => {
    globalThis.Pebble = origPebble;
    resetState();
  });

  it('queues incoming alert AppMessages, cycles via up/down, and dispatches ACK on select', () => {
    main();
    assert.equal(typeof listeners.appmessage, 'function');

    onAppMessageReceived({
      CMD: 1,
      TICKET_ID: 'tick-101',
      TITLE: 'West Tower Temp Spike',
      PRIORITY: 'CRITICAL',
      AUTHOR: 'safety-monitor',
      BODY: 'Thermal reading exceeded 30C',
    });
    onAppMessageReceived({
      CMD: 1,
      TICKET_ID: 'tick-102',
      TITLE: 'Perch Sensor Offline',
      PRIORITY: 'HIGH',
      AUTHOR: 'safety-monitor',
      BODY: 'Camera offline',
    });

    assert.equal(getCurrentState().pendingCount, 2);
    onDownClicked();
    assert.equal(getCurrentState().currentAlertIndex, 1);
    onUpClicked();
    assert.equal(getCurrentState().currentAlertIndex, 0);

    onSelectClicked();
    assert.equal(sentMessages.length, 1);
    assert.equal(sentMessages[0].TICKET_ID, 'tick-101');
    assert.equal(getCurrentState().pendingCount, 1);
  });
});
