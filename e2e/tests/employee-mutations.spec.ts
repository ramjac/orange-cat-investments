import { expect, test } from '@playwright/test';
import { employeeBaseUrl, loadE2ECredentials } from '../support/personas';
import { loginEmployeeViaCredentials } from '../support/forgejo';

test('Employee VHR, timesheet submit/approve, and payroll run mutations succeed with Double-Submit CSRF', async ({
  browser,
}) => {
  const creds = loadE2ECredentials();
  const baseUrl = employeeBaseUrl();

  // 1. Veterinary role records a clinical VHR checkup
  const vetCtx = await browser.newContext();
  const vetPage = await vetCtx.newPage();
  try {
    await loginEmployeeViaCredentials(vetPage, baseUrl, creds.employees.elena);
    await vetPage.getByTestId('tab-vhr').click();

    const vhrReqPromise = vetPage.waitForRequest(
      (req) => req.url().includes('/api/v1/workforce/vhr') && req.method() === 'POST'
    );
    const vhrRespPromise = vetPage.waitForResponse(
      (res) => res.url().includes('/api/v1/workforce/vhr') && res.request().method() === 'POST'
    );
    await vetPage.locator('textarea[placeholder*="clinical findings"]').fill(
      `E2E VHR checkup ${Date.now()}: healthy coat and bright eyes`
    );
    await vetPage.getByTestId('vhr-submit-btn').click();

    const vhrReq = await vhrReqPromise;
    const vhrResp = await vhrRespPromise;
    expect(vhrReq.headers()['x-csrf-token']).toBeTruthy();
    expect([200, 201]).toContain(vhrResp.status());
  } finally {
    await vetCtx.close();
  }

  // 2. HR role submits a timesheet, approves it, and runs monthly payroll
  const hrCtx = await browser.newContext();
  const hrPage = await hrCtx.newPage();
  try {
    await loginEmployeeViaCredentials(hrPage, baseUrl, creds.employees.alice);

    await hrPage.getByTestId('tab-timesheets').click();
    const uniqueShiftDate = new Date(
      Date.UTC(2023, 0, 1) + (Math.floor(Date.now() / 1000) % 1000) * 86_400_000
    )
      .toISOString()
      .slice(0, 10);
    await hrPage.locator('input[type="date"]').first().fill(uniqueShiftDate);

    const tsReqPromise = hrPage.waitForRequest(
      (req) => req.url().includes('/api/v1/workforce/timesheets') && req.method() === 'POST'
    );
    const tsRespPromise = hrPage.waitForResponse(
      (res) => res.url().includes('/api/v1/workforce/timesheets') && res.request().method() === 'POST'
    );
    await hrPage.getByTestId('timesheet-submit-btn').click();

    const tsReq = await tsReqPromise;
    const tsResp = await tsRespPromise;
    expect(tsReq.headers()['x-csrf-token']).toBeTruthy();
    expect([200, 201]).toContain(tsResp.status());

    // Approve first submitted timesheet row if visible
    const approveBtn = hrPage.locator('button.btn-approve').first();
    if (await approveBtn.isVisible({ timeout: 5_000 }).catch(() => false)) {
      const approveReqPromise = hrPage.waitForRequest(
        (req) => req.url().includes('/api/v1/workforce/timesheets/') && req.method() === 'PUT'
      );
      const approveRespPromise = hrPage.waitForResponse(
        (res) => res.url().includes('/api/v1/workforce/timesheets/') && res.request().method() === 'PUT'
      );
      await approveBtn.click();
      expect((await approveReqPromise).headers()['x-csrf-token']).toBeTruthy();
      expect((await approveRespPromise).status()).toBe(200);
    }

    await hrPage.getByTestId('tab-payroll').click();
    const payrollReqPromise = hrPage.waitForRequest(
      (req) => req.url().includes('/api/v1/workforce/payroll/run') && req.method() === 'POST'
    );
    const payrollRespPromise = hrPage.waitForResponse(
      (res) => res.url().includes('/api/v1/workforce/payroll/run') && res.request().method() === 'POST'
    );
    await hrPage.getByTestId('payroll-run-btn').click();
    expect((await payrollReqPromise).headers()['x-csrf-token']).toBeTruthy();
    expect([200, 201]).toContain((await payrollRespPromise).status());
  } finally {
    await hrCtx.close();
  }
});
