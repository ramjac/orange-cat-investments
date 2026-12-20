import { describe, it, expect } from 'vitest';
import {
  readCsrfCookie,
  generateIdempotencyKey,
  isPasswordValid,
  normalizeStatements,
  extractErasureCertificate,
  buildMonthlyStatementPayload,
  buildForm1099BPayload,
} from './api.js';

describe('customer-portal api helpers', () => {
  it('reads and decodes csrf_token from cookie strings', () => {
    expect(readCsrfCookie('foo=bar; csrf_token=abc%2B123%3D; other=1')).toBe('abc+123=');
    expect(readCsrfCookie('session=only')).toBe('');
    expect(readCsrfCookie('')).toBe('');
  });

  it('generates UUID v4 idempotency keys', () => {
    const key1 = generateIdempotencyKey();
    const key2 = generateIdempotencyKey();
    expect(key1).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i);
    expect(key1).not.toBe(key2);
  });

  it('enforces NIST password complexity policy', () => {
    expect(isPasswordValid('short1!')).toBe(false);
    expect(isPasswordValid('alllowercase1!')).toBe(false);
    expect(isPasswordValid('ALLUPPERCASE1!')).toBe(false);
    expect(isPasswordValid('NoDigitsHere!')).toBe(false);
    expect(isPasswordValid('NoSpecial1234')).toBe(false);
    expect(isPasswordValid('ValidPass#2026')).toBe(true);
  });

  it('normalizes both bare array and { items } statement payloads', () => {
    const arr = [{ statement_id: 's1' }];
    expect(normalizeStatements(arr)).toEqual(arr);
    expect(normalizeStatements({ items: arr })).toEqual(arr);
    expect(normalizeStatements(null)).toEqual([]);
  });

  it('unwraps nested certificate object from GDPR erasure response', () => {
    const inner = { certificate_id: 'cert-123', digital_signature: 'sig-xyz' };
    expect(extractErasureCertificate({ status: 'erased', certificate: inner })).toEqual(inner);
    expect(extractErasureCertificate(inner)).toEqual(inner);
    expect(extractErasureCertificate(null)).toBeNull();
  });

  it('builds canonical monthly_summary and form_1099b request payloads', () => {
    expect(buildMonthlyStatementPayload('03', 2026)).toEqual({
      type: 'monthly_summary',
      month: 3,
      year: 2026,
    });
    expect(buildForm1099BPayload('2025')).toEqual({
      type: 'form_1099b',
      year: 2025,
    });
  });
});
