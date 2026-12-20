import { describe, it, expect, vi } from 'vitest';
import {
  readCsrfCookie,
  createApiFetch,
  normalizeCareSchedule,
  parseIncidentEvent,
} from './api.js';

describe('employee-portal api helpers', () => {
  it('reads employee_csrf_token and __Host-employee-csrf-token cookies', () => {
    expect(readCsrfCookie('foo=1; employee_csrf_token=tok%2D1')).toBe('tok-1');
    expect(readCsrfCookie('__Host-employee-csrf-token=host%2Dtok')).toBe('host-tok');
    expect(readCsrfCookie('')).toBe('');
  });

  it('attaches same-origin credentials and X-CSRF-Token on mutating requests only', async () => {
    let token = '';
    let unauthorizedCount = 0;
    const calls = [];
    const fetchImpl = vi.fn(async (url, opts) => {
      calls.push({ url, opts });
      if (url === '/api/v1/employee/csrf') {
        return {
          ok: true,
          status: 200,
          json: async () => ({ csrf_token: 'seeded-csrf-999' }),
        };
      }
      if (url === '/api/v1/workforce/expired') {
        return { ok: false, status: 401, json: async () => ({}) };
      }
      return { ok: true, status: 200, json: async () => ({ ok: true }) };
    });

    const { apiFetch } = createApiFetch({
      fetchImpl,
      getCsrfToken: () => token,
      setCsrfToken: (v) => { token = v; },
      hasSession: () => true,
      onUnauthorized: () => { unauthorizedCount += 1; },
    });

    await apiFetch('/api/v1/workforce/employees');
    expect(calls[0].opts.credentials).toBe('same-origin');
    expect(calls[0].opts.headers['X-CSRF-Token']).toBeUndefined();

    await apiFetch('/api/v1/workforce/care-schedules/1/medical-hold', {
      method: 'POST',
      body: JSON.stringify({ emergency_medical_hold: true }),
    });
    const postCall = calls.find((c) => c.opts.method === 'POST');
    expect(postCall.opts.headers['X-CSRF-Token']).toBe('seeded-csrf-999');
    expect(postCall.opts.headers['Content-Type']).toBe('application/json');

    await apiFetch('/api/v1/workforce/expired');
    expect(unauthorizedCount).toBe(1);
  });

  it('normalizes care schedules and parses incident SSE events', () => {
    const sched = normalizeCareSchedule('feline-1', {
      dietary_plan: 'Salmon pate',
      emergency_medical_hold: 1,
    });
    expect(sched.feline_id).toBe('feline-1');
    expect(sched.feeding_times).toEqual([]);
    expect(sched.emergency_medical_hold).toBe(true);

    expect(parseIncidentEvent('{"incident_id":"inc-1","title":"Alert"}')).toEqual({
      incident_id: 'inc-1',
      title: 'Alert',
    });
    expect(parseIncidentEvent('')).toBeNull();
  });
});
