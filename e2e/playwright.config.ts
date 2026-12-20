import { execFileSync } from 'node:child_process';
import { defineConfig } from '@playwright/test';

function hasCertutil(): boolean {
  try {
    execFileSync('which', ['certutil'], { stdio: 'ignore' });
    return true;
  } catch {
    return false;
  }
}

const proxyPort = Number(process.env.E2E_PROXY_PORT || '18443');
const useProxy = process.env.E2E_USE_PROXY !== '0';

// Enforce strict TLS whenever certutil is installed (including CI) or
// E2E_INSECURE_TLS=0 is explicitly requested. Fall back on workstations
// without libnss3-tools unless strict TLS is requested.
const ignoreHTTPSErrors =
  process.env.E2E_INSECURE_TLS === '1'
    ? true
    : process.env.E2E_INSECURE_TLS === '0'
      ? false
      : !hasCertutil();

export default defineConfig({
  testDir: './tests',
  workers: 1,
  fullyParallel: false,
  timeout: 60_000,
  expect: {
    timeout: 15_000,
  },
  retries: process.env.CI ? 1 : 0,
  reporter: [['list'], ['html', { open: 'never', outputFolder: 'playwright-report' }]],
  globalSetup: require.resolve('./global-setup'),
  use: {
    headless: true,
    ignoreHTTPSErrors,
    trace: 'on-first-retry',
    screenshot: 'only-on-failure',
    ...(useProxy ? { proxy: { server: `http://127.0.0.1:${proxyPort}` } } : {}),
    launchOptions: {
      executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH || undefined,
    },
  },
  projects: [
    {
      name: 'chromium',
      use: { browserName: 'chromium' },
    },
  ],
});
