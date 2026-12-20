import { expect, test } from '@playwright/test';
import { customerBaseUrl, loadE2ECredentials } from '../support/personas';
import { loginCustomerViaZitadel } from '../support/zitadel';

test('Customer ZITADEL OIDC login and RP-initiated logout', async ({ page }) => {
  const creds = loadE2ECredentials();
  const baseUrl = customerBaseUrl();

  await loginCustomerViaZitadel(page, baseUrl, {
    loginName: creds.customers.arthur.email,
    password: creds.customers.arthur.password,
  });

  // Verify session endpoint succeeds and opaque session + csrf cookies exist
  const sessResp = await page.request.get(`${baseUrl}/api/v1/customer/auth/session`);
  expect(sessResp.status()).toBe(200);
  const sessBody = await sessResp.json();
  expect(sessBody.customer_id).toBe(creds.customers.arthur.customer_id);

  const cookies = await page.context().cookies(baseUrl);
  const cookieNames = cookies.map((c) => c.name);
  expect(cookieNames).toContain('csrf_token');
  expect(
    cookieNames.includes('__Host-customer-session') || cookieNames.includes('customer_session')
  ).toBe(true);

  // Sign out and confirm ZITADEL / BFF session termination returns to auth gate
  const logoutPromise = page.waitForResponse(
    (r) => r.url().includes('/api/v1/customer/auth/logout') && r.request().method() === 'POST'
  );
  await page.getByTestId('customer-signout-btn').click();
  const logoutResp = await logoutPromise;
  expect(logoutResp.status()).toBe(200);

  await expect(page.getByTestId('customer-oidc-login-btn')).toBeVisible({ timeout: 25_000 });
});
