import { expect, Page } from '@playwright/test';

/**
 * Drives the real browser Forgejo OAuth2 Authorization Code login flow
 * (including Forgejo /user/login and first-time OAuth2 consent grant).
 */
export async function loginEmployeeViaForgejoOAuth(
  page: Page,
  employeeUrl: string,
  creds: { username: string; password: string }
): Promise<void> {
  await page.goto(employeeUrl, { waitUntil: 'domcontentloaded' });
  const oauthBtn = page.getByTestId('employee-forgejo-login-btn');
  await expect(oauthBtn).toBeVisible({ timeout: 20_000 });
  await oauthBtn.click();

  // Forgejo may ask for /user/login first or go straight to consent if session exists
  await page.waitForURL((url) => url.hostname.includes('forgejo') || url.href.startsWith(employeeUrl), {
    timeout: 20_000,
  });

  if (page.url().includes('/user/login')) {
    const userInput = page.locator('input[name="user_name"], #user_name').first();
    await expect(userInput).toBeVisible({ timeout: 15_000 });
    await userInput.fill(creds.username);
    await page.locator('input[name="password"], #password').first().fill(creds.password);
    await page.locator('button.ui.primary.button, button[type="submit"]').first().click();
  }

  // First-time OAuth2 grant consent screen (/login/oauth/authorize -> POST /login/oauth/grant)
  const signOutBtn = page.getByTestId('employee-signout-btn');
  const authorizeBtn = page.locator(
    'form[action*="/login/oauth/grant"] button[type="submit"], button:has-text("Authorize Application")'
  ).first();

  const state = await Promise.race([
    signOutBtn.waitFor({ state: 'visible', timeout: 20_000 }).then(() => 'portal'),
    authorizeBtn.waitFor({ state: 'visible', timeout: 20_000 }).then(() => 'consent'),
  ]);
  if (state === 'consent') {
    await authorizeBtn.click();
    await expect(signOutBtn).toBeVisible({ timeout: 20_000 });
  }
}

/**
 * Signs in through the Employee Portal's Forgejo credential fallback form.
 */
export async function loginEmployeeViaCredentials(
  page: Page,
  employeeUrl: string,
  creds: { username: string; password: string }
): Promise<void> {
  await page.goto(employeeUrl, { waitUntil: 'domcontentloaded' });
  const toggleBtn = page.getByTestId('employee-cred-toggle-btn');
  await expect(toggleBtn).toBeVisible({ timeout: 20_000 });
  await toggleBtn.click();

  await page.getByTestId('employee-cred-username').fill(creds.username);
  await page.getByTestId('employee-cred-password').fill(creds.password);
  await page.getByTestId('employee-cred-submit-btn').click();
  await expect(page.getByTestId('employee-signout-btn')).toBeVisible({ timeout: 20_000 });
}
