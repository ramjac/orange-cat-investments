/**
 * Pure helper utilities and CSRF-enforcing fetch boundary for Employee Web Portal.
 */

export const MUTATING_METHODS = new Set(['POST', 'PUT', 'PATCH', 'DELETE']);

export function readCsrfCookie(cookieStr = typeof document !== 'undefined' ? document.cookie : '') {
  const str = String(cookieStr || '');
  const match = str.match(/(?:^|;\s*)employee_csrf_token=([^;]+)/);
  if (match) return decodeURIComponent(match[1]);
  const hostMatch = str.match(/(?:^|;\s*)__Host-employee-csrf-token=([^;]+)/);
  if (hostMatch) return decodeURIComponent(hostMatch[1]);
  return '';
}

export function createApiFetch({
  fetchImpl = (...args) => globalThis.fetch(...args),
  getCsrfToken,
  setCsrfToken,
  hasSession,
  onUnauthorized,
  readCookie = () => readCsrfCookie(),
} = {}) {
  async function ensureCsrfToken() {
    const existing = getCsrfToken ? getCsrfToken() : '';
    if (existing) return existing;
    let resolved = '';
    try {
      const res = await fetchImpl('/api/v1/employee/csrf', { credentials: 'same-origin' });
      if (res && res.ok) {
        const data = await res.json().catch(() => ({}));
        resolved = data.csrf_token || readCookie();
      } else {
        resolved = readCookie();
      }
    } catch {
      resolved = readCookie();
    }
    if (setCsrfToken) setCsrfToken(resolved);
    return resolved;
  }

  async function apiFetch(path, options = {}) {
    const method = (options.method || 'GET').toUpperCase();
    const headers = { ...(options.headers || {}) };
    if (options.body !== undefined && !headers['Content-Type']) {
      headers['Content-Type'] = 'application/json';
    }
    if (MUTATING_METHODS.has(method)) {
      headers['X-CSRF-Token'] = await ensureCsrfToken();
    }
    const res = await fetchImpl(path, { credentials: 'same-origin', ...options, method, headers });
    if (res && res.status === 401 && hasSession && hasSession()) {
      if (onUnauthorized) onUnauthorized();
    }
    return res;
  }

  return { apiFetch, ensureCsrfToken };
}

export function normalizeCareSchedule(felineId, data = {}) {
  const safe = data && typeof data === 'object' ? data : {};
  return {
    schedule_id: safe.schedule_id || '',
    feline_id: safe.feline_id || felineId,
    dietary_plan: safe.dietary_plan || '',
    feeding_times: Array.isArray(safe.feeding_times) ? [...safe.feeding_times] : [],
    special_medical_needs: safe.special_medical_needs || '',
    preferred_perch_zone: safe.preferred_perch_zone || '',
    emergency_medical_hold: Boolean(safe.emergency_medical_hold),
    caretaker_id: safe.caretaker_id || '',
  };
}

export function parseIncidentEvent(raw) {
  if (!raw) return null;
  const payload = typeof raw === 'string' ? JSON.parse(raw) : raw;
  if (!payload || typeof payload !== 'object') return null;
  return payload;
}
