import { expect, test } from '@playwright/test';
import { employeeBaseUrl, loadE2ECredentials } from '../support/personas';
import { loginEmployeeViaCredentials, loginEmployeeViaForgejoOAuth } from '../support/forgejo';

test('Employee Forgejo OAuth2 login, credential login fallback, and CSRF-protected logout', async ({
  page,
}) => {
  const creds = loadE2ECredentials();
  const baseUrl = employeeBaseUrl();

  // 1. Forgejo OAuth2 browser redirect flow (incl. first-run consent grant)
  await loginEmployeeViaForgejoOAuth(page, baseUrl, creds.employees.bob);

  const sessResp = await page.request.get(`${baseUrl}/api/v1/employee/auth/session`);
  expect(sessResp.status()).toBe(200);
  const session = await sessResp.json();
  expect(session.role).toBe('facilities');

  const logoutPromise = page.waitForResponse(
    (r) => r.url().includes('/api/v1/employee/auth/logout') && r.request().method() === 'POST'
  );
  await page.getByTestId('employee-signout-btn').click();
  expect((await logoutPromise).status()).toBe(200);
  await expect(page.getByTestId('employee-forgejo-login-btn')).toBeVisible({ timeout: 20_000 });

  // 2. Credential fallback login
  await loginEmployeeViaCredentials(page, baseUrl, creds.employees.alice);
  const aliceSess = await (await page.request.get(`${baseUrl}/api/v1/employee/auth/session`)).json();
  expect(aliceSess.role).toBe('hr');

  const logout2Promise = page.waitForResponse(
    (r) => r.url().includes('/api/v1/employee/auth/logout') && r.request().method() === 'POST'
  );
  await page.getByTestId('employee-signout-btn').click();
  expect((await logout2Promise).status()).toBe(200);
});
