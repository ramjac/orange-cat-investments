import fs from 'node:fs';
import path from 'node:path';

export interface CustomerCreds {
  customer_id: string;
  username: string;
  email: string;
  password: string;
}

export interface EmployeeCreds {
  username: string;
  password: string;
  email: string;
  role: string;
}

export interface E2ECredentials {
  environment: string;
  customers: {
    arthur: CustomerCreds;
    chloe: CustomerCreds;
  };
  employees: {
    elena: EmployeeCreds;
    alice: EmployeeCreds;
    bob: EmployeeCreds;
  };
  pebble_gateway_token?: string;
}

export function loadE2ECredentials(): E2ECredentials {
  const candidates = [
    process.env.E2E_CREDENTIALS_FILE,
    path.resolve(__dirname, '../../e2e-credentials.json'),
  ].filter(Boolean) as string[];

  for (const filePath of candidates) {
    if (fs.existsSync(filePath)) {
      return JSON.parse(fs.readFileSync(filePath, 'utf-8')) as E2ECredentials;
    }
  }

  throw new Error(
    `E2E credentials file not found (checked: ${candidates.join(', ')}). Run ./scripts/provision-e2e-identities.sh first.`
  );
}

export function customerBaseUrl(): string {
  return (process.env.E2E_CUSTOMER_URL || 'https://dev.customer.oci.local').replace(/\/+$/, '');
}

export function employeeBaseUrl(): string {
  return (process.env.E2E_EMPLOYEE_URL || 'https://dev.employee.oci.local').replace(/\/+$/, '');
}

export function pebbleProxyBaseUrl(): string {
  return (process.env.E2E_PEBBLE_PROXY_URL || 'https://dev.pebble-proxy.oci.local').replace(/\/+$/, '');
}
