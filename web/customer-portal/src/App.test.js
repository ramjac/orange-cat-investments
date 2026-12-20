import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest';
import { mount, flushPromises } from '@vue/test-utils';
import App from './App.vue';

function jsonResponse(body, status = 200) {
  return Promise.resolve({
    ok: status >= 200 && status < 300,
    status,
    json: () => Promise.resolve(body),
    text: () => Promise.resolve(JSON.stringify(body)),
  });
}

describe('Customer Portal App.vue', () => {
  let origFetch;

  beforeEach(() => {
    origFetch = globalThis.fetch;
    document.cookie = 'csrf_token=test-csrf-token-123; path=/';
  });

  afterEach(() => {
    globalThis.fetch = origFetch;
    vi.restoreAllMocks();
  });

  it('shows ZITADEL sign-in gate when unauthenticated', async () => {
    globalThis.fetch = vi.fn(() => jsonResponse({ error: 'unauthorized' }, 401));
    const wrapper = mount(App);
    await flushPromises();

    expect(wrapper.find('[data-testid="customer-oidc-login-btn"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="customer-register-btn"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="customer-signout-btn"]').exists()).toBe(false);
  });

  it('submits trade orders with CSRF + Idempotency-Key and surfaces 422 medical hold halt', async () => {
    let orderCallOptions = null;
    globalThis.fetch = vi.fn((url, opts = {}) => {
      if (url === '/api/v1/customer/auth/session') {
        return jsonResponse({
          customer_id: '11111111-1111-7111-8111-111111111111',
          name: 'Test Investor',
          email: 'investor@example.test',
        });
      }
      if (String(url).startsWith('/api/v1/customer/portfolio?')) {
        return jsonResponse({
          portfolio_id: '22222222-2222-7222-8222-222222222222',
          account_name: 'Primary Portfolio',
          total_balance_usd: 15000,
          cash_balance_usd: 5000,
          ytd_return_pct: 4.5,
          holdings: [],
        });
      }
      if (url === '/api/v1/customer/trading/orders') {
        orderCallOptions = opts;
        return jsonResponse(
          { error: 'algorithmic trading halted: emergency medical hold active' },
          422
        );
      }
      return jsonResponse([]);
    });

    const wrapper = mount(App);
    await flushPromises();

    expect(wrapper.find('[data-testid="customer-signout-btn"]').exists()).toBe(true);
    await wrapper.find('[data-testid="tab-trading"]').trigger('click');
    await wrapper.find('form').trigger('submit.prevent');
    await flushPromises();

    expect(orderCallOptions).not.toBeNull();
    expect(orderCallOptions.headers['X-CSRF-Token']).toBe('test-csrf-token-123');
    expect(orderCallOptions.headers['Idempotency-Key']).toMatch(
      /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i
    );
    expect(wrapper.find('[data-testid="toast-banner"]').text()).toContain('halted');
  });

  it('generates statements and unwraps GDPR erasure certificate ID', async () => {
    const generatedPayloads = [];
    globalThis.fetch = vi.fn((url, opts = {}) => {
      if (url === '/api/v1/customer/auth/session') {
        return jsonResponse({
          customer_id: '11111111-1111-7111-8111-111111111111',
          name: 'Test Investor',
          email: 'investor@example.test',
        });
      }
      if (url === '/api/v1/customer/statements/generate') {
        const body = JSON.parse(opts.body);
        generatedPayloads.push(body);
        return jsonResponse(
          {
            statement_id: `stmt-${body.type}`,
            statement_type: body.type,
            period: String(body.year),
            generated_at: '2026-04-01T00:00:00Z',
            file_size_bytes: 2048,
          },
          201
        );
      }
      if (url === '/api/v1/customer/privacy/gdpr-erasure') {
        return jsonResponse({
          status: 'erased',
          certificate: {
            certificate_id: 'cert-uuid-999',
            erasure_timestamp: '2026-04-01T00:05:00Z',
            tables_scrubbed: ['core_invest.customers'],
            digital_signature: 'hmac-sig-ok',
          },
        });
      }
      return jsonResponse([]);
    });

    const wrapper = mount(App);
    await flushPromises();

    await wrapper.find('[data-testid="tab-statements"]').trigger('click');
    await flushPromises();
    await wrapper.find('[data-testid="generate-monthly-btn"]').trigger('click');
    await flushPromises();
    await wrapper.find('[data-testid="generate-1099b-btn"]').trigger('click');
    await flushPromises();

    expect(generatedPayloads).toEqual([
      { type: 'monthly_summary', month: 3, year: 2026 },
      { type: 'form_1099b', year: 2025 },
    ]);
    expect(wrapper.findAll('[data-testid="statement-download-btn"]').length).toBe(2);

    await wrapper.find('[data-testid="tab-privacy"]').trigger('click');
    await wrapper.find('[data-testid="gdpr-open-btn"]').trigger('click');
    await wrapper.find('[data-testid="gdpr-confirm-input"]').setValue('DELETE');
    await wrapper.find('[data-testid="gdpr-submit-btn"]').trigger('click');
    await flushPromises();

    expect(wrapper.find('[data-testid="gdpr-certificate-id"]').text()).toBe('cert-uuid-999');
    expect(wrapper.find('[data-testid="gdpr-cert-download-btn"]').exists()).toBe(true);
  });

  it('renders protobuf *_usd holding fields without crashing', async () => {
    globalThis.fetch = vi.fn((url) => {
      if (url === '/api/v1/customer/auth/session') {
        return jsonResponse({
          customer_id: '018e0000-0000-7000-8000-000000000099',
          name: 'Arthur Pendelton',
          email: 'arthur@oci.local',
        });
      }
      if (String(url).startsWith('/api/v1/customer/portfolio?')) {
        return jsonResponse({
          portfolio_id: '018f3a9a-2222-7000-8000-000000000002',
          account_name: 'Arthur Core Portfolio',
          total_balance_usd: 128450.75,
          cash_balance_usd: 32100.25,
          holdings: [
            {
              holding_id: 'h-1',
              portfolio_id: '018f3a9a-2222-7000-8000-000000000002',
              symbol: 'NVDA',
              quantity: 85,
              avg_price_usd: 110.2,
              current_price_usd: 138.8,
              market_value_usd: 11798.0,
            },
          ],
        });
      }
      return jsonResponse([]);
    });

    const wrapper = mount(App);
    await flushPromises();

    expect(wrapper.find('[data-testid="customer-signout-btn"]').exists()).toBe(true);
    expect(wrapper.text()).toContain('NVDA');
    expect(wrapper.text()).toContain('$110.20');
    expect(wrapper.text()).toContain('$138.80');
    expect(wrapper.text()).toContain('$11,798.00');
  });
});
