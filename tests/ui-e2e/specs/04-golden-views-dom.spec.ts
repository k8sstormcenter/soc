import {
  test,
  expect,
  ERROR_PATTERNS,
  getClusterName,
  hasRoleAuth,
  openLiveViewAndAssertHealthy,
} from '../fixtures/auth';

const LATENCY_BUDGET_MS = Number.parseInt(process.env.PX_VIEW_LATENCY_BUDGET_MS || '45000', 10);

test.describe('Spec 04 — Tier 3 Live Browser Golden Fixture DOM Verification', () => {
  test('dx/apparmor renders golden-probe catalog row, Complain badge, and drill-down details', async ({
    adminPage,
  }) => {
    test.skip(!hasRoleAuth('admin'), 'Admin auth credentials not configured.');
    const cluster = getClusterName();

    const result = await openLiveViewAndAssertHealthy(adminPage, cluster, 'dx/apparmor', {
      namespace: 'golden-probe',
    });
    expect(result.durationMs, 'dx/apparmor exceeded latency budget').toBeLessThanOrEqual(
      LATENCY_BUDGET_MS,
    );

    const body = adminPage.locator('body');
    await expect(body).toContainText('golden-probe', { timeout: 30_000 });
    await expect(body).toContainText('golden-app', { timeout: 30_000 });
    await expect(body).toContainText('Complain', { timeout: 30_000 });

    await adminPage.getByText('golden-app').first().click();
    await expect(body).toContainText('golden-app-sbob', { timeout: 30_000 });
    await expect(body).toContainText('/tmp/golden-allowed', { timeout: 30_000 });
    await expect(body).toContainText('/etc/shadow', { timeout: 30_000 });

    const drilldownText = await body.innerText();
    const foundErrors: string[] = [];
    for (const pattern of ERROR_PATTERNS) {
      const match = drilldownText.match(pattern);
      if (match) {
        foundErrors.push(`dx/apparmor drill-down: matched ${pattern} ("${match[0]}")`);
      }
    }
    expect(foundErrors, `dx/apparmor drill-down reported errors:\n${foundErrors.join('\n')}`).toEqual(
      [],
    );
  });

  test('dx/sbob_topology, dx/process_forest, and dx/dns_resolve render golden-probe entities cleanly', async ({
    adminPage,
  }) => {
    test.skip(!hasRoleAuth('admin'), 'Admin auth credentials not configured.');
    const cluster = getClusterName();

    const processForest = await openLiveViewAndAssertHealthy(
      adminPage,
      cluster,
      'dx/process_forest',
      { start_time: '-1h', namespace: 'golden-probe' },
    );
    const processForestGrpc = processForest.grpcWebResponses.join('\n');
    await expect
      .poll(
        async () => {
          const text = `${await adminPage.locator('body').innerText()}\n${processForestGrpc}`;
          return text.includes('golden-probe') || text.includes('golden-app');
        },
        {
          timeout: 20_000,
          message:
            'Expected dx/process_forest DOM or gRPC-Web payload to contain golden-probe or golden-app',
        },
      )
      .toBeTruthy();
    const pfElements = await adminPage.locator('[role="row"], tbody tr, svg, canvas').count();
    expect(pfElements, 'dx/process_forest should render visible rows or graph elements').toBeGreaterThan(
      0,
    );

    for (const scriptId of ['dx/sbob_topology', 'dx/dns_resolve'] as const) {
      const viewResult = await openLiveViewAndAssertHealthy(adminPage, cluster, scriptId, {
        start_time: '-1h',
      });
      expect(viewResult.domText.trim().length, `${scriptId} should render non-empty DOM`).toBeGreaterThan(
        0,
      );
      const elementCount = await adminPage.locator('[role="row"], tbody tr, svg, canvas').count();
      expect(
        elementCount,
        `${scriptId} should render visible rows or graph elements`,
      ).toBeGreaterThan(0);
    }
  });

  test('dx/incident_topology renders timeline/graph workspace and controls cleanly', async ({
    adminPage,
  }) => {
    test.skip(!hasRoleAuth('admin'), 'Admin auth credentials not configured.');
    const cluster = getClusterName();

    const result = await openLiveViewAndAssertHealthy(adminPage, cluster, 'dx/incident_topology', {
      start_time: '-5h',
    });
    expect(
      result.domText.trim().length,
      'dx/incident_topology should render non-empty workspace DOM',
    ).toBeGreaterThan(0);
    expect(
      result.durationMs,
      `dx/incident_topology exceeded latency budget ${LATENCY_BUDGET_MS}ms (took ${result.durationMs}ms)`,
    ).toBeLessThanOrEqual(LATENCY_BUDGET_MS);
  });
});
