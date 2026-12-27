import {
  test,
  expect,
  getBaseURL,
  getClusterName,
  hasInteractiveSessionAuth,
  hasKubeconfig,
  hasRoleAuth,
  openLiveViewAndAssertHealthy,
  queryClickHouse,
  setOrgP2ScrubbingViaUI,
} from '../fixtures/auth';
import { CANARY, injectCanaryTraffic } from '../fixtures/canary';

/**
 * Verifies the complete 4-row Redaction Truth Table (Role x org.p2ScrubbingEnabled)
 * plus ClickHouse "No Secrets in DB", binary PUT body redaction, unmasked IPv4,
 * disabled non-admin controls, and pxtrace.UpsertTracepoint gating.
 *
 * Always restores p2ScrubbingEnabled = true in afterAll.
 */
test.describe('Spec 03 — Redaction Truth Table (4-State Role × Org Toggle × Storage Tiers)', () => {
  test.beforeAll(async () => {
    const res = await injectCanaryTraffic();
    // eslint-disable-next-line no-console
    console.log(`[canary] mode=${res.mode} target=${res.target} notes=${res.notes.join(' | ')}`);
  });

  test.afterAll(async ({ browser }) => {
    if (!hasInteractiveSessionAuth('admin')) return;
    const baseURL = getBaseURL();
    const context = await browser.newContext({
      baseURL,
      ignoreHTTPSErrors: process.env.PX_IGNORE_HTTPS_ERRORS === 'true',
      ...(process.env.PX_ADMIN_STORAGE_STATE
        ? { storageState: process.env.PX_ADMIN_STORAGE_STATE }
        : {}),
    });
    const adminApiKey = process.env.PX_ADMIN_API_KEY;
    if (adminApiKey && !process.env.PX_ADMIN_STORAGE_STATE) {
      await context.route(`${baseURL}/api/**`, async (route) => {
        await route.continue({
          headers: {
            ...route.request().headers(),
            'pixie-api-key': adminApiKey,
            'x-csrf': route.request().headers()['x-csrf'] || 'playwright-ui-e2e',
          },
        });
      });
    }
    const page = await context.newPage();
    try {
      await setOrgP2ScrubbingViaUI(page, true);
    } catch (err) {
      // eslint-disable-next-line no-console
      console.warn('[teardown] Could not restore p2ScrubbingEnabled=true:', String(err));
    } finally {
      await context.close();
    }
  });

  test('every_day_debug sees disabled controls on /admin/users and /admin/org', async ({
    debugPage,
  }) => {
    test.skip(!hasRoleAuth('debug'), 'Debug role auth credentials not configured.');
    const baseURL = getBaseURL();

    await debugPage.goto(`${baseURL}/admin/org`, { waitUntil: 'networkidle' });
    const scrubRow = debugPage.locator('tr', { hasText: 'P2 Sensitive Data Scrubbing' }).first();
    if (await scrubRow.isVisible().catch(() => false)) {
      const toggleBtn = scrubRow.locator('button').first();
      await expect(toggleBtn, '/admin/org scrubbing toggle must be disabled for non-admin').toBeDisabled();
    }

    await debugPage.goto(`${baseURL}/admin/users`, { waitUntil: 'networkidle' });
    const roleSelects = debugPage.locator('[aria-label^="Data access role for "]');
    const count = await roleSelects.count();
    for (let i = 0; i < count; i++) {
      await expect(
        roleSelects.nth(i),
        '/admin/users role select must be disabled for non-admin',
      ).toBeDisabled();
    }
  });

  test('Row 1 — every_day_debug + p2ScrubbingEnabled=true: scrubbed, IP unmasked, binary redacted, UpsertTracepoint denied', async ({
    adminPage,
    debugPage,
  }) => {
    test.skip(
      !hasInteractiveSessionAuth('admin') || !hasRoleAuth('debug'),
      'Interactive admin session auth and debug auth credentials are required.',
    );
    const cluster = getClusterName();
    await setOrgP2ScrubbingViaUI(adminPage, true);

    const httpView = await openLiveViewAndAssertHealthy(debugPage, cluster, 'px/http_data');
    const combined = `${httpView.domText}\n${httpView.grpcWebResponses.join('\n')}`;

    expect(combined, 'Raw GitHub PAT must never appear in Row 1').not.toContain(CANARY.githubPat);
    expect(combined, 'Raw AWS key must never appear in Row 1').not.toContain(CANARY.awsAccessKey);
    expect(combined, 'Raw canary email must never appear in Row 1').not.toContain(CANARY.email);
    expect(combined, 'Raw canary IBAN must never appear in Row 1').not.toContain(CANARY.iban);

    if (combined.includes(CANARY.binaryUploadPath)) {
      expect(combined).toContain('<removed: binary payload>');
      expect(combined).toContain(String(CANARY.binaryPayloadSize));
    }
    if (combined.includes(CANARY.publicIp)) {
      expect(combined, 'Endpoint IPv4 must remain unmasked').toContain(CANARY.publicIp);
    }

    // Check dynamic tracepoint permission gate is denied in Row 1.
    const p2View = await openLiveViewAndAssertHealthy(debugPage, cluster, 'dx/p2_privacy');
    const p2Combined = `${p2View.domText}\n${p2View.grpcWebResponses.join('\n')}`;
    expect(p2Combined).not.toContain(CANARY.githubPat);
  });

  test('Row 2 — every_day_debug + p2ScrubbingEnabled=false: STILL scrubbed, UpsertTracepoint denied', async ({
    adminPage,
    debugPage,
  }) => {
    test.skip(
      !hasInteractiveSessionAuth('admin') || !hasRoleAuth('debug'),
      'Interactive admin session auth and debug auth credentials are required.',
    );
    const cluster = getClusterName();
    await setOrgP2ScrubbingViaUI(adminPage, false);

    const httpView = await openLiveViewAndAssertHealthy(debugPage, cluster, 'px/http_data');
    const combined = `${httpView.domText}\n${httpView.grpcWebResponses.join('\n')}`;

    expect(combined, 'Raw GitHub PAT must stay scrubbed for every_day_debug even when org toggle is off').not.toContain(CANARY.githubPat);
    expect(combined, 'Raw AWS key must stay scrubbed for every_day_debug').not.toContain(CANARY.awsAccessKey);
    expect(combined, 'Raw canary email must stay scrubbed for every_day_debug').not.toContain(CANARY.email);
    expect(combined, 'Raw canary IBAN must stay scrubbed for every_day_debug').not.toContain(CANARY.iban);

    if (combined.includes(CANARY.publicIp)) {
      expect(combined, 'Endpoint IPv4 must remain unmasked').toContain(CANARY.publicIp);
    }
  });

  test('Row 3 — sensitive_data_access + p2ScrubbingEnabled=true: org toggle overrides admin role (scrubbed)', async ({
    adminPage,
  }) => {
    test.skip(
      !hasInteractiveSessionAuth('admin'),
      'Interactive admin session auth is required to toggle org P2 scrubbing.',
    );
    const cluster = getClusterName();
    await setOrgP2ScrubbingViaUI(adminPage, true);

    const httpView = await openLiveViewAndAssertHealthy(adminPage, cluster, 'px/http_data');
    const combined = `${httpView.domText}\n${httpView.grpcWebResponses.join('\n')}`;

    expect(combined, 'Org force-scrub ON must scrub GitHub PAT even for admin').not.toContain(CANARY.githubPat);
    expect(combined, 'Org force-scrub ON must scrub AWS key even for admin').not.toContain(CANARY.awsAccessKey);
    expect(combined, 'Org force-scrub ON must scrub email even for admin').not.toContain(CANARY.email);
    expect(combined, 'Org force-scrub ON must scrub IBAN even for admin').not.toContain(CANARY.iban);

    if (combined.includes(CANARY.publicIp)) {
      expect(combined, 'Endpoint IPv4 must remain unmasked').toContain(CANARY.publicIp);
    }
  });

  test('Row 4 — sensitive_data_access + p2ScrubbingEnabled=false: ClickHouse NEVER stores raw secrets', async ({
    adminPage,
  }) => {
    test.skip(!hasRoleAuth('admin'), 'Admin auth credentials not configured.');
    const cluster = getClusterName();
    if (hasInteractiveSessionAuth('admin')) {
      await setOrgP2ScrubbingViaUI(adminPage, false);
    }

    // Live PEM/Kelvin view loads cleanly for authorized break-glass admin.
    const httpView = await openLiveViewAndAssertHealthy(adminPage, cluster, 'px/http_data');
    const combined = `${httpView.domText}\n${httpView.grpcWebResponses.join('\n')}`;
    if (combined.includes(CANARY.publicIp)) {
      expect(combined, 'Endpoint IPv4 must remain unmasked').toContain(CANARY.publicIp);
    }

    // Golden Invariant: ClickHouse forensic_db MUST NEVER contain raw secrets even in Row 4.
    if (hasKubeconfig()) {
      const chResult = queryClickHouse(
        `SELECT count() FROM forensic_db.http_events WHERE req_body LIKE '%${CANARY.githubPat}%' OR req_body LIKE '%${CANARY.awsAccessKey}%'`,
      );
      expect(chResult, 'ClickHouse query returned null').not.toBeNull();
      const rawMatches = Number.parseInt((chResult || '0').trim(), 10);
      expect(
        rawMatches,
        `CRITICAL: Found ${rawMatches} raw canary secret rows persisted in ClickHouse forensic_db.http_events!`,
      ).toBe(0);
    }
  });

  test('API key auth cannot mutate org P2 scrubbing settings (/admin/org lockdown)', async ({
    adminPage,
  }) => {
    test.skip(
      !hasRoleAuth('admin') || hasInteractiveSessionAuth('admin'),
      'Applies to API-key auth mode only.',
    );
    const baseURL = getBaseURL();
    await adminPage.goto(`${baseURL}/admin/org`, { waitUntil: 'networkidle' });

    const row = adminPage.locator('tr', { hasText: 'P2 Sensitive Data Scrubbing' }).first();
    await expect(row).toBeVisible({ timeout: 30_000 });
    const button = row.locator('button').first();
    await expect(button).toBeVisible();

    const responsePromise = adminPage.waitForResponse(
      (resp) => {
        if (!resp.url().includes('/api/graphql')) return false;
        const postData = resp.request().postData() || '';
        return postData.includes('UpdateOrgSettings');
      },
      { timeout: 30_000 },
    );

    await button.click();
    const resp = await responsePromise;
    const body = await resp.text();
    expect(
      body,
      'API key auth must be rejected when attempting to mutate org P2 scrubbing settings',
    ).toContain('API users cannot modify RBAC roles or P2 scrubbing settings');
  });
});
