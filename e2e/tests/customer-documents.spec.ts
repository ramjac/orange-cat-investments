import { expect, test } from '@playwright/test';
import { customerBaseUrl } from '../support/personas';

test('Customer registration, monthly PDF + 1099-B download, and GDPR erasure certificate PDF', async ({
  page,
}) => {
  const baseUrl = customerBaseUrl();
  const uniqueEmail = `e2e.investor.${Date.now()}@oci.local`;

  await page.goto(baseUrl, { waitUntil: 'domcontentloaded' });
  await page.getByTestId('customer-register-btn').click();

  await page.getByTestId('register-fullname').fill('E2E Test Investor');
  await page.getByTestId('register-email').fill(uniqueEmail);
  await page.getByTestId('register-password').fill('OciE2e!Pass2026#');

  const regRespPromise = page.waitForResponse(
    (res) => res.url().includes('/api/v1/customer/auth/register') && res.request().method() === 'POST'
  );
  await page.getByTestId('register-submit-btn').click();
  const regResp = await regRespPromise;
  expect(regResp.status()).toBe(201);
  await expect(page.getByTestId('customer-signout-btn')).toBeVisible({ timeout: 20_000 });

  // Generate Monthly Statement & Form 1099-B PDFs
  await page.getByTestId('tab-statements').click();

  const monthlyPromise = page.waitForResponse(
    (res) => res.url().includes('/api/v1/customer/statements/generate') && res.request().method() === 'POST'
  );
  await page.getByTestId('generate-monthly-btn').click();
  const monthlyResp = await monthlyPromise;
  expect([200, 201]).toContain(monthlyResp.status());
  const monthlyDoc = await monthlyResp.json();
  expect(monthlyDoc.statement_id).toBeTruthy();

  const taxPromise = page.waitForResponse(
    (res) => res.url().includes('/api/v1/customer/statements/generate') && res.request().method() === 'POST'
  );
  await page.getByTestId('generate-1099b-btn').click();
  const taxResp = await taxPromise;
  expect([200, 201]).toContain(taxResp.status());
  const taxDoc = await taxResp.json();
  expect(taxDoc.statement_id).toBeTruthy();

  // Verify both generated PDF documents download cleanly as valid PDF 1.4 bytes
  for (const stmtId of [monthlyDoc.statement_id, taxDoc.statement_id]) {
    const dlResp = await page.request.get(`${baseUrl}/api/v1/customer/statements/${stmtId}/download`);
    expect(dlResp.status()).toBe(200);
    const contentType = dlResp.headers()['content-type'] || '';
    expect(contentType.toLowerCase()).toContain('application/pdf');
    const buf = await dlResp.body();
    expect(buf.subarray(0, 5).toString('ascii')).toBe('%PDF-');
  }

  // Execute GDPR Article 17 Erasure and verify legal certificate PDF download
  await page.getByTestId('tab-privacy').click();
  await page.getByTestId('gdpr-open-btn').click();
  await page.getByTestId('gdpr-confirm-input').fill('DELETE');

  const gdprPromise = page.waitForResponse(
    (res) => res.url().includes('/api/v1/customer/privacy/gdpr-erasure') && res.request().method() === 'POST'
  );
  await page.getByTestId('gdpr-submit-btn').click();
  const gdprResp = await gdprPromise;
  expect(gdprResp.status()).toBe(200);

  const certIdEl = page.getByTestId('gdpr-certificate-id');
  await expect(certIdEl).toBeVisible();
  const certId = (await certIdEl.textContent())?.trim() || '';
  expect(certId).toBeTruthy();
  expect(certId).not.toBe('undefined');

  const certDlResp = await page.request.get(
    `${baseUrl}/api/v1/customer/privacy/gdpr-certificate/${encodeURIComponent(certId)}/download`
  );
  expect(certDlResp.status()).toBe(200);
  const certBuf = await certDlResp.body();
  expect(certBuf.subarray(0, 5).toString('ascii')).toBe('%PDF-');
});
