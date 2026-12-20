import { expect, test } from '@playwright/test';
import {
  employeeBaseUrl,
  loadE2ECredentials,
  pebbleProxyBaseUrl,
} from '../support/personas';
import { loginEmployeeViaCredentials } from '../support/forgejo';

test('Pebble gateway enforces bearer auth and delivers incident alerts for watch ACK', async ({
  page,
}) => {
  const creds = loadE2ECredentials();
  const empUrl = employeeBaseUrl();
  const pebbleUrl = pebbleProxyBaseUrl();
  const gatewayToken =
    process.env.PEBBLE_GATEWAY_TOKEN || creds.pebble_gateway_token || '';
  expect(gatewayToken).toBeTruthy();

  // 1. Unauthenticated requests to Pebble companion endpoints must return 401
  const unauthResp = await page.request.get(`${pebbleUrl}/ops/pebble/alerts`);
  expect(unauthResp.status()).toBe(401);

  const wrongAuthResp = await page.request.post(`${pebbleUrl}/ops/pebble/ack`, {
    headers: { Authorization: 'Bearer invalid-pebble-token' },
    data: { ticket_id: 'nonexistent', operator_id: 'watch-e2e' },
  });
  expect(wrongAuthResp.status()).toBe(401);

  // 2. Raise a critical workplace incident through Employee Portal
  const incidentTitle = `E2E Pebble Watch Alert ${Date.now()}`;
  await loginEmployeeViaCredentials(page, empUrl, creds.employees.alice);
  await page.getByTestId('tab-incidents').click();

  await page.locator('input[placeholder*="Alpha Perch"]').fill(incidentTitle);
  await page
    .locator('select:has(option[value="habitat_disruption"])')
    .selectOption('habitat_disruption');
  await page
    .locator('select:has(option[value="critical"])')
    .selectOption('critical');
  await page
    .locator('textarea[placeholder*="Describe what occurred"]')
    .fill('Automated E2E verification of Pebble watch proxy token auth + ACK');

  const createRespPromise = page.waitForResponse(
    (res) =>
      res.url().includes('/api/v1/workforce/incidents') &&
      res.request().method() === 'POST'
  );
  await page.getByTestId('incident-submit-btn').click();
  const createResp = await createRespPromise;
  expect([200, 201]).toContain(createResp.status());

  // 3. Poll /ops/pebble/alerts with Bearer token until Worker fanout arrives
  let matchedTicketId = '';
  await expect
    .poll(
      async () => {
        const res = await page.request.get(`${pebbleUrl}/ops/pebble/alerts`, {
          headers: { Authorization: `Bearer ${gatewayToken}` },
        });
        if (res.status() !== 200) return '';
        const alerts = (await res.json()) as Array<{
          ticket_id?: string;
          title?: string;
        }>;
        const hit = alerts.find((a) => (a.title || '').includes(incidentTitle));
        if (hit && hit.ticket_id) {
          matchedTicketId = hit.ticket_id;
        }
        return matchedTicketId;
      },
      { timeout: 30_000, intervals: [500, 1000, 2000] }
    )
    .not.toBe('');

  // 4. Acknowledge alert from companion bridge endpoint with Bearer token
  const ackResp = await page.request.post(`${pebbleUrl}/ops/pebble/ack`, {
    headers: {
      Authorization: `Bearer ${gatewayToken}`,
      'Content-Type': 'application/json',
    },
    data: {
      ticket_id: matchedTicketId,
      operator_id: 'e2e_pebble_watch',
      action: 'acknowledged',
    },
  });
  expect([200, 204]).toContain(ackResp.status());
});
