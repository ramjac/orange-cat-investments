import { expect, test } from '@playwright/test';
import { customerBaseUrl, employeeBaseUrl, loadE2ECredentials } from '../support/personas';
import { loginEmployeeViaCredentials } from '../support/forgejo';
import { loginCustomerViaZitadel } from '../support/zitadel';

test.describe('Cross-portal Emergency Medical Hold halts customer trading', () => {
  let holdActivated = false;

  test.afterAll(async ({ browser }) => {
    if (!holdActivated) return;
    const creds = loadE2ECredentials();
    const empUrl = employeeBaseUrl();
    const ctx = await browser.newContext();
    try {
      const page = await ctx.newPage();
      await loginEmployeeViaCredentials(page, empUrl, creds.employees.elena);
      await page.getByTestId('tab-care').click();
      await page.getByRole('button', { name: /Garfield/i }).click();
      const banner = page.getByTestId('medical-hold-banner');
      await expect(banner).toBeVisible({ timeout: 15_000 });
      if (/\bactive\b/.test((await banner.getAttribute('class')) ?? '')) {
        const clearPromise = page.waitForResponse(
          (res) => res.url().includes('/medical-hold') && res.request().method() === 'POST'
        );
        await page.getByTestId('medical-hold-toggle-btn').click();
        await clearPromise;
      }
    } finally {
      await ctx.close();
    }
  });

  test('Dr. Elena toggles medical hold -> Chloe trade returns 422 halted -> clear restores trading', async ({
    browser,
  }) => {
    const creds = loadE2ECredentials();
    const empUrl = employeeBaseUrl();
    const custUrl = customerBaseUrl();

    const empCtx = await browser.newContext();
    const custCtx = await browser.newContext();
    const empPage = await empCtx.newPage();
    const custPage = await custCtx.newPage();

    try {
      await loginEmployeeViaCredentials(empPage, empUrl, creds.employees.elena);
      await empPage.getByTestId('tab-care').click();
      await empPage.getByRole('button', { name: /Garfield/i }).click();
      const banner = empPage.getByTestId('medical-hold-banner');
      await expect(banner).toBeVisible({ timeout: 15_000 });

      // Ensure baseline is INACTIVE before testing activation
      if (/\bactive\b/.test((await banner.getAttribute('class')) ?? '')) {
        const resetResp = empPage.waitForResponse(
          (res) => res.url().includes('/medical-hold') && res.request().method() === 'POST'
        );
        await empPage.getByTestId('medical-hold-toggle-btn').click();
        expect([200, 201]).toContain((await resetResp).status());
        await expect(banner).toHaveClass(/inactive/);
      }

      // 1. Activate Emergency Medical Hold as veterinary role
      const holdOnReqPromise = empPage.waitForRequest(
        (req) => req.url().includes('/medical-hold') && req.method() === 'POST'
      );
      const holdOnRespPromise = empPage.waitForResponse(
        (res) => res.url().includes('/medical-hold') && res.request().method() === 'POST'
      );
      await empPage.getByTestId('medical-hold-toggle-btn').click();
      const holdOnReq = await holdOnReqPromise;
      const holdOnResp = await holdOnRespPromise;
      expect(holdOnReq.headers()['x-csrf-token']).toBeTruthy();
      expect(holdOnResp.status()).toBe(200);
      holdActivated = true;
      await expect(banner).toHaveClass(/active/);

      // 2. Customer trade attempt must be halted with 422
      await loginCustomerViaZitadel(custPage, custUrl, {
        loginName: creds.customers.chloe.email,
        password: creds.customers.chloe.password,
      });
      await custPage.getByTestId('tab-trading').click();

      const haltedOrderPromise = custPage.waitForResponse(
        (res) => res.url().includes('/api/v1/customer/trading/orders') && res.request().method() === 'POST'
      );
      await custPage.getByTestId('order-submit-btn').click();
      const haltedResp = await haltedOrderPromise;
      expect(haltedResp.status()).toBe(422);
      await expect(custPage.getByTestId('toast-banner')).toContainText(/halted/i);

      // 3. Clear Medical Hold and verify trading resumes
      const holdOffRespPromise = empPage.waitForResponse(
        (res) => res.url().includes('/medical-hold') && res.request().method() === 'POST'
      );
      await empPage.getByTestId('medical-hold-toggle-btn').click();
      expect((await holdOffRespPromise).status()).toBe(200);
      holdActivated = false;
      await expect(banner).toHaveClass(/inactive/);

      const resumedOrderPromise = custPage.waitForResponse(
        (res) => res.url().includes('/api/v1/customer/trading/orders') && res.request().method() === 'POST'
      );
      await custPage.getByTestId('order-submit-btn').click();
      const resumedResp = await resumedOrderPromise;
      expect([200, 201]).toContain(resumedResp.status());
    } finally {
      await empCtx.close();
      await custCtx.close();
    }
  });
});
