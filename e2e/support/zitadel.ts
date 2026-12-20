import { expect, Page } from '@playwright/test';

/**
 * Drives the real browser ZITADEL OIDC Authorization Code + PKCE flow from the
 * Customer Portal auth gate through ZITADEL v2.48 /ui/login and back.
 */
export async function loginCustomerViaZitadel(
  page: Page,
  customerUrl: string,
  creds: { loginName: string; password: string }
): Promise<void> {
  await page.goto(customerUrl, { waitUntil: 'domcontentloaded' });
  const signInBtn = page.getByTestId('customer-oidc-login-btn');
  await expect(signInBtn).toBeVisible({ timeout: 20_000 });
  await signInBtn.click();

  // ZITADEL v2.48 Login UI: step 1 = loginName
  const loginNameInput = page.locator('input[name="loginName"], #loginName').first();
  await expect(loginNameInput).toBeVisible({ timeout: 20_000 });
  await loginNameInput.fill(creds.loginName);
  await page.locator('#submit-button, button[type="submit"]').first().click();

  // Step 2 = password
  const passwordInput = page.locator('input[name="password"], #password').first();
  await expect(passwordInput).toBeVisible({ timeout: 20_000 });
  await passwordInput.fill(creds.password);
  await page.locator('#submit-button, button[type="submit"]').first().click();

  // Handle optional ZITADEL MFA enrollment prompt if shown (skip)
  const skipBtn = page.locator('button:has-text("Skip"), a:has-text("Skip")').first();
  const signOutBtn = page.getByTestId('customer-signout-btn');
  const outcome = await Promise.race([
    signOutBtn.waitFor({ state: 'visible', timeout: 25_000 }).then(() => 'portal'),
    skipBtn.waitFor({ state: 'visible', timeout: 25_000 }).then(() => 'skip'),
  ]);
  if (outcome === 'skip') {
    await skipBtn.click();
    await expect(signOutBtn).toBeVisible({ timeout: 20_000 });
  }
}
