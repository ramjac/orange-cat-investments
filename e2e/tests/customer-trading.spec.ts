import { expect, test } from '@playwright/test';
import { customerBaseUrl, loadE2ECredentials } from '../support/personas';
import { loginCustomerViaZitadel } from '../support/zitadel';

test('Customer submits trade order and 1-click Zoomie Pounce with CSRF & Idempotency-Key', async ({
  page,
}) => {
  const creds = loadE2ECredentials();
  const baseUrl = customerBaseUrl();

  await loginCustomerViaZitadel(page, baseUrl, {
    loginName: creds.customers.chloe.email,
    password: creds.customers.chloe.password,
  });

  await page.getByTestId('tab-trading').click();

  const orderReqPromise = page.waitForRequest(
    (req) => req.url().includes('/api/v1/customer/trading/orders') && req.method() === 'POST'
  );
  const orderRespPromise = page.waitForResponse(
    (res) => res.url().includes('/api/v1/customer/trading/orders') && res.request().method() === 'POST'
  );

  await page.getByTestId('order-symbol').selectOption('AAPL');
  await page.getByTestId('order-side').selectOption('buy');
  await page.getByTestId('order-quantity').fill('2');
  await page.getByTestId('order-submit-btn').click();

  const orderReq = await orderReqPromise;
  const orderResp = await orderRespPromise;
  expect(orderReq.headers()['x-csrf-token']).toBeTruthy();
  expect(orderReq.headers()['idempotency-key']).toMatch(
    /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i
  );
  expect([200, 201]).toContain(orderResp.status());

  const pounceRespPromise = page.waitForResponse(
    (res) => res.url().includes('/api/v1/customer/trading/orders') && res.request().method() === 'POST'
  );
  await page.getByTestId('zoomie-pounce-btn').click();
  const pounceResp = await pounceRespPromise;
  expect([200, 201]).toContain(pounceResp.status());
});
