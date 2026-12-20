import { expect, test } from '@playwright/test';
import { customerBaseUrl, employeeBaseUrl, loadE2ECredentials } from '../support/personas';
import { loginEmployeeViaCredentials } from '../support/forgejo';
import { loginCustomerViaZitadel } from '../support/zitadel';

test('Double-Submit CSRF rejects mutating requests without X-CSRF-Token (403)', async ({
  browser,
}) => {
  const creds = loadE2ECredentials();
  const custUrl = customerBaseUrl();
  const empUrl = employeeBaseUrl();

  // Customer protected routes without X-CSRF-Token
  const custCtx = await browser.newContext();
  const custPage = await custCtx.newPage();
  try {
    await loginCustomerViaZitadel(custPage, custUrl, {
      loginName: creds.customers.arthur.email,
      password: creds.customers.arthur.password,
    });

    const order403 = await custPage.request.post(`${custUrl}/api/v1/customer/trading/orders`, {
      data: { symbol: 'AAPL', side: 'buy', quantity: 1, order_type: 'market' },
    });
    expect(order403.status()).toBe(403);

    const logout403 = await custPage.request.post(`${custUrl}/api/v1/customer/auth/logout`);
    expect(logout403.status()).toBe(403);
  } finally {
    await custCtx.close();
  }

  // Employee protected routes without X-CSRF-Token
  const empCtx = await browser.newContext();
  const empPage = await empCtx.newPage();
  try {
    await loginEmployeeViaCredentials(empPage, empUrl, creds.employees.bob);

    const ticket403 = await empPage.request.post(`${empUrl}/api/v1/ops/tickets`, {
      data: { title: 'CSRF negative test', description: 'Should fail 403', priority: 'low' },
    });
    expect(ticket403.status()).toBe(403);

    const empLogout403 = await empPage.request.post(`${empUrl}/api/v1/employee/auth/logout`);
    expect(empLogout403.status()).toBe(403);
  } finally {
    await empCtx.close();
  }
});
