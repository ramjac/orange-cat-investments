import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { startGatewayConnectProxy } from './support/gateway-proxy';
import { customerBaseUrl, employeeBaseUrl, pebbleProxyBaseUrl } from './support/personas';

function assertDevTargetOnly(rawUrl: string, label: string): void {
  const parsed = new URL(rawUrl);
  const host = parsed.hostname.toLowerCase();
  if (host.includes('oci-core') || host.includes('production')) {
    throw new Error(`REFUSED: ${label} (${rawUrl}) targets production.`);
  }
  if ((host === 'oci.local' || host.endsWith('.oci.local')) && !host.startsWith('dev.')) {
    throw new Error(`REFUSED: ${label} (${rawUrl}) must target a dev.*.oci.local staging host, never production.`);
  }
}

function importCaIntoChromiumNss(caPath: string): void {
  if (!fs.existsSync(caPath)) {
    throw new Error(`OCI_CA_CERT_FILE does not exist: ${caPath}`);
  }
  try {
    execFileSync('which', ['certutil'], { stdio: 'ignore' });
  } catch {
    console.warn('[e2e] certutil (libnss3-tools) not found; Chromium NSS store not updated.');
    return;
  }
  const nssDir = path.join(os.homedir(), '.pki', 'nssdb');
  fs.mkdirSync(nssDir, { recursive: true });
  try {
    execFileSync('certutil', ['-d', `sql:${nssDir}`, '-L'], { stdio: 'ignore' });
  } catch {
    execFileSync('certutil', ['-N', '-d', `sql:${nssDir}`, '--empty-password'], { stdio: 'ignore' });
  }
  try {
    execFileSync('certutil', ['-d', `sql:${nssDir}`, '-D', '-n', 'OCI LAN Root CA'], { stdio: 'ignore' });
  } catch {
    // Ignore if not previously present
  }
  execFileSync(
    'certutil',
    ['-d', `sql:${nssDir}`, '-A', '-t', 'C,,', '-n', 'OCI LAN Root CA', '-i', caPath],
    { stdio: 'inherit' }
  );
}

export default async function globalSetup(): Promise<() => Promise<void>> {
  assertDevTargetOnly(customerBaseUrl(), 'E2E_CUSTOMER_URL');
  assertDevTargetOnly(employeeBaseUrl(), 'E2E_EMPLOYEE_URL');
  assertDevTargetOnly(pebbleProxyBaseUrl(), 'E2E_PEBBLE_PROXY_URL');

  const caFile = process.env.OCI_CA_CERT_FILE;
  if (caFile) {
    importCaIntoChromiumNss(caFile);
  }

  if (process.env.E2E_USE_PROXY === '0') {
    return async () => {};
  }

  const listenPort = Number(process.env.E2E_PROXY_PORT || '18443');
  const ingressIp = process.env.OCI_INGRESS_IP || '127.0.0.1';
  const gatewayPort = Number(process.env.GATEWAY_PORT || '443');

  const proxy = await startGatewayConnectProxy({ listenPort, ingressIp, gatewayPort });
  return async () => {
    await proxy.close();
  };
}
