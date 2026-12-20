import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest';
import { mount, flushPromises } from '@vue/test-utils';
import App from './App.vue';

function jsonResponse(body, status = 200) {
  return Promise.resolve({
    ok: status >= 200 && status < 300,
    status,
    json: () => Promise.resolve(body),
    text: () => Promise.resolve(JSON.stringify(body)),
  });
}

describe('Employee Portal App.vue', () => {
  let origFetch;
  let origEventSource;
  let latestEventSource;

  beforeEach(() => {
    origFetch = globalThis.fetch;
    origEventSource = globalThis.EventSource;
    document.cookie = 'employee_csrf_token=emp-csrf-abc; path=/';

    latestEventSource = null;
    class StubEventSource {
      constructor(url) {
        this.url = url;
        this.listeners = {};
        this.closed = false;
        latestEventSource = this;
      }
      addEventListener(type, cb) {
        this.listeners[type] = this.listeners[type] || [];
        this.listeners[type].push(cb);
      }
      emit(type, payload) {
        const list = this.listeners[type] || [];
        for (const cb of list) {
          cb({ data: JSON.stringify(payload) });
        }
      }
      close() {
        this.closed = true;
      }
    }
    globalThis.EventSource = StubEventSource;
  });

  afterEach(() => {
    globalThis.fetch = origFetch;
    globalThis.EventSource = origEventSource;
    vi.restoreAllMocks();
  });

  it('shows Forgejo OAuth2 and credential login controls when unauthenticated', async () => {
    globalThis.fetch = vi.fn(() => jsonResponse({ error: 'unauthorized' }, 401));
    const wrapper = mount(App);
    await flushPromises();

    expect(wrapper.find('[data-testid="employee-forgejo-login-btn"]').exists()).toBe(true);
    await wrapper.find('[data-testid="employee-cred-toggle-btn"]').trigger('click');
    expect(wrapper.find('[data-testid="employee-cred-username"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="employee-cred-password"]').exists()).toBe(true);
  });

  it('wires Emergency Medical Hold toggle to backend API and reverts on 403 denial', async () => {
    const felineId = '33333333-3333-7333-8333-333333333333';
    let holdCall = null;
    let holdDenied = false;

    globalThis.fetch = vi.fn((url, opts = {}) => {
      if (url === '/api/v1/employee/auth/session') {
        return jsonResponse({
          employee_id: '44444444-4444-7444-8444-444444444444',
          name: 'Dr. Test Vet',
          role: 'veterinary',
          department: 'Feline Health',
        });
      }
      if (url === '/api/v1/workforce/employees') {
        return jsonResponse({
          items: [
            {
              employee_id: felineId,
              employee_type: 'feline',
              first_name: 'FelineOne',
              role_title: 'Chief Observation Officer',
            },
          ],
        });
      }
      if (url === `/api/v1/workforce/care-schedules/${felineId}`) {
        return jsonResponse({
          schedule_id: 'sched-1',
          feline_id: felineId,
          dietary_plan: 'Salmon',
          feeding_times: ['08:00'],
          emergency_medical_hold: false,
        });
      }
      if (url === `/api/v1/workforce/care-schedules/${felineId}/medical-hold`) {
        holdCall = opts;
        if (holdDenied) {
          return jsonResponse({ error: 'policy denied: veterinary role required' }, 403);
        }
        return jsonResponse({
          schedule_id: 'sched-1',
          feline_id: felineId,
          dietary_plan: 'Salmon',
          feeding_times: ['08:00'],
          emergency_medical_hold: true,
        });
      }
      return jsonResponse([]);
    });

    const wrapper = mount(App);
    await flushPromises();

    expect(wrapper.find('[data-testid="medical-hold-banner"]').classes()).toContain('inactive');
    await wrapper.find('[data-testid="medical-hold-toggle-btn"]').trigger('click');
    await flushPromises();

    expect(holdCall).not.toBeNull();
    expect(holdCall.method).toBe('POST');
    expect(holdCall.headers['X-CSRF-Token']).toBe('emp-csrf-abc');
    expect(wrapper.find('[data-testid="medical-hold-banner"]').classes()).toContain('active');

    // Verify 403 does not falsely flip UI state
    holdDenied = true;
    await wrapper.find('[data-testid="medical-hold-toggle-btn"]').trigger('click');
    await flushPromises();
    expect(wrapper.find('[data-testid="medical-hold-banner"]').classes()).toContain('active');
    expect(wrapper.find('[data-testid="toast-banner"]').text()).toContain('policy denied');
  });

  it('displays SSE emergency incident banner and ACKs via CSRF-protected PUT', async () => {
    let ackCall = null;
    globalThis.fetch = vi.fn((url, opts = {}) => {
      if (url === '/api/v1/employee/auth/session') {
        return jsonResponse({
          employee_id: '44444444-4444-7444-8444-444444444444',
          name: 'Ops Staff',
          role: 'ops',
        });
      }
      if (url === '/api/v1/workforce/incidents/inc-sse-77/status') {
        ackCall = opts;
        return jsonResponse({ incident_id: 'inc-sse-77', status: 'under_review' });
      }
      return jsonResponse([]);
    });

    const wrapper = mount(App);
    await flushPromises();

    expect(latestEventSource).not.toBeNull();
    expect(latestEventSource.url).toBe('/api/v1/employee/incidents/stream');

    latestEventSource.emit('incident', {
      incident_id: 'inc-sse-77',
      title: 'Zone Alpha Door Ajar',
      severity: 'critical',
      room_zone: 'Alpha Perch',
      description: 'Sensor triggered on north hatch',
    });
    await flushPromises();

    expect(wrapper.find('[data-testid="emergency-alert-banner"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="emergency-alert-banner"]').text()).toContain('Zone Alpha Door Ajar');

    await wrapper.find('[data-testid="emergency-alert-ack-btn"]').trigger('click');
    await flushPromises();

    expect(ackCall).not.toBeNull();
    expect(ackCall.method).toBe('PUT');
    expect(ackCall.headers['X-CSRF-Token']).toBe('emp-csrf-abc');
    expect(JSON.parse(ackCall.body).status).toBe('under_review');
    expect(wrapper.find('[data-testid="emergency-alert-banner"]').exists()).toBe(false);
  });
});
