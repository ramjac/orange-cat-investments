import { expect, test } from '@playwright/test';
import { employeeBaseUrl, loadE2ECredentials } from '../support/personas';
import { loginEmployeeViaCredentials } from '../support/forgejo';

test('Workplace incident triggers SSE emergency banner and ACK transitions status to under_review', async ({
  browser,
}) => {
  const creds = loadE2ECredentials();
  const baseUrl = employeeBaseUrl();
  const incidentTitle = `E2E Habitat Sensor Alert ${Date.now()}`;

  const watcherCtx = await browser.newContext();
  const reporterCtx = await browser.newContext();
  const watcherPage = await watcherCtx.newPage();
  const reporterPage = await reporterCtx.newPage();

  try {
    // 1. Open watcher session so SSE stream (/api/v1/employee/incidents/stream) is connected
    await loginEmployeeViaCredentials(watcherPage, baseUrl, creds.employees.bob);
    await watcherPage.waitForTimeout(1000);

    // 2. Log a habitat_disruption incident from reporter session
    await loginEmployeeViaCredentials(reporterPage, baseUrl, creds.employees.alice);
    await reporterPage.getByTestId('tab-incidents').click();

    await reporterPage.locator('input[placeholder*="Alpha Perch"]').fill(incidentTitle);
    await reporterPage.locator('select:has(option[value="habitat_disruption"])').selectOption('habitat_disruption');
    await reporterPage.locator('select:has(option[value="critical"])').selectOption('critical');
    await reporterPage.locator('textarea[placeholder*="Describe what occurred"]').fill(
      'Automated E2E verification of RabbitMQ -> Worker -> SSE incident broadcast'
    );

    const createRespPromise = reporterPage.waitForResponse(
      (res) => res.url().includes('/api/v1/workforce/incidents') && res.request().method() === 'POST'
    );
    await reporterPage.getByTestId('incident-submit-btn').click();
    const createResp = await createRespPromise;
    expect([200, 201]).toContain(createResp.status());

    // 3. Assert SSE banner appears on watcher portal and ACK updates status
    const alertBanner = watcherPage.getByTestId('emergency-alert-banner');
    await expect(alertBanner).toBeVisible({ timeout: 30_000 });
    await expect(alertBanner).toContainText(incidentTitle);

    const ackReqPromise = watcherPage.waitForRequest(
      (req) =>
        req.url().includes('/api/v1/workforce/incidents/') &&
        req.url().endsWith('/status') &&
        req.method() === 'PUT'
    );
    const ackRespPromise = watcherPage.waitForResponse(
      (res) =>
        res.url().includes('/api/v1/workforce/incidents/') &&
        res.url().endsWith('/status') &&
        res.request().method() === 'PUT'
    );

    await watcherPage.getByTestId('emergency-alert-ack-btn').click();
    const ackReq = await ackReqPromise;
    const ackResp = await ackRespPromise;
    expect(ackReq.headers()['x-csrf-token']).toBeTruthy();
    expect(ackResp.status()).toBe(200);
    const ackBody = await ackResp.json();
    expect(ackBody.status).toBe('under_review');
    await expect(alertBanner).toBeHidden();
  } finally {
    await watcherCtx.close();
    await reporterCtx.close();
  }
});
