/**
 * Pure helper utilities for the Customer Web Portal (extracted for Vitest coverage).
 */

export function readCsrfCookie(cookieStr = typeof document !== 'undefined' ? document.cookie : '') {
  const match = String(cookieStr || '').match(/(?:^|;\s*)csrf_token=([^;]+)/);
  return match ? decodeURIComponent(match[1]) : '';
}

export function generateIdempotencyKey() {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID();
  }
  return 'xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx'.replace(/[xy]/g, (c) => {
    const r = (Math.random() * 16) | 0;
    const v = c === 'x' ? r : (r & 0x3) | 0x8;
    return v.toString(16);
  });
}

export function isPasswordValid(password) {
  const p = String(password || '');
  return (
    p.length >= 8 &&
    /[A-Z]/.test(p) &&
    /[a-z]/.test(p) &&
    /[0-9]/.test(p) &&
    /[^A-Za-z0-9]/.test(p)
  );
}

export function normalizeStatements(data) {
  if (Array.isArray(data)) return data;
  if (data && Array.isArray(data.items)) return data.items;
  return [];
}

export function extractErasureCertificate(data) {
  if (!data || typeof data !== 'object') return null;
  return data.certificate && typeof data.certificate === 'object' ? data.certificate : data;
}

export function buildMonthlyStatementPayload(month, year) {
  return {
    type: 'monthly_summary',
    month: parseInt(month, 10),
    year: parseInt(year, 10),
  };
}

export function buildForm1099BPayload(taxYear) {
  return {
    type: 'form_1099b',
    year: parseInt(taxYear, 10),
  };
}
