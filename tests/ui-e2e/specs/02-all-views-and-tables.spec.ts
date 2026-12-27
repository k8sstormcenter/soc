import {
  test,
  expect,
  getClusterName,
  hasKubeconfig,
  hasRoleAuth,
  openLiveViewAndAssertHealthy,
  queryClickHouse,
} from '../fixtures/auth';

const VIEW_MATRIX = [
  // Core Pixie views
  'px/cluster',
  'px/nodes',
  'px/namespaces',
  'px/pods',
  'px/http_data',
  'px/dns_data',
  // All 25 Governance & Forensics dx/* views
  'dx/apparmor',
  'dx/dns_resolve',
  'dx/external_contacts',
  'dx/fragment_detail',
  'dx/fullchain',
  'dx/incident_topology',
  'dx/kpi_case',
  'dx/kpi_proof',
  'dx/kube_api',
  'dx/otlp_gateway',
  'dx/p2_privacy',
  'dx/process_forest',
  'dx/profile_compare',
  'dx/profile_coverage',
  'dx/proof_coverage',
  'dx/rogue_state',
  'dx/rule_detail',
  'dx/sbob_topology',
  'dx/shadow_fragments',
  'dx/shadow_profiles',
  'dx/shadow_sbob',
  'dx/shadow_trace',
  'dx/signatures',
  'dx/tls_handshakes',
  'dx/websocket_data',
] as const;

const LATENCY_BUDGET_MS = Number.parseInt(process.env.PX_VIEW_LATENCY_BUDGET_MS || '45000', 10);

test.describe('Spec 02 — Complete View & Table Matrix (Admin & Every-Day-Debug)', () => {
  test('All px/* and dx/* views load cleanly as adminPage', async ({ adminPage }) => {
    test.setTimeout(360_000);
    test.skip(!hasRoleAuth('admin'), 'Admin auth credentials not configured.');
    const cluster = getClusterName();

    for (const scriptId of VIEW_MATRIX) {
      const extraParams =
        scriptId === 'dx/otlp_gateway'
          ? { gateway: 'golden-probe/golden-otlp-gateway' }
          : undefined;
      const result = await openLiveViewAndAssertHealthy(adminPage, cluster, scriptId, extraParams);
      expect(
        result.domText.trim().length,
        `View ${scriptId} (admin) should render non-empty DOM`,
      ).toBeGreaterThan(0);
      expect(
        result.durationMs,
        `View ${scriptId} (admin) exceeded latency budget ${LATENCY_BUDGET_MS}ms (took ${result.durationMs}ms)`,
      ).toBeLessThanOrEqual(LATENCY_BUDGET_MS);
    }
  });

  test('All px/* and dx/* views load cleanly as debugPage', async ({ debugPage }) => {
    test.setTimeout(360_000);
    test.skip(!hasRoleAuth('debug'), 'Debug role auth credentials not configured.');
    const cluster = getClusterName();

    for (const scriptId of VIEW_MATRIX) {
      const extraParams =
        scriptId === 'dx/otlp_gateway'
          ? { gateway: 'golden-probe/golden-otlp-gateway' }
          : undefined;
      const result = await openLiveViewAndAssertHealthy(debugPage, cluster, scriptId, extraParams);
      expect(
        result.domText.trim().length,
        `View ${scriptId} (every_day_debug) should render non-empty DOM`,
      ).toBeGreaterThan(0);
      expect(
        result.durationMs,
        `View ${scriptId} (every_day_debug) exceeded latency budget ${LATENCY_BUDGET_MS}ms (took ${result.durationMs}ms)`,
      ).toBeLessThanOrEqual(LATENCY_BUDGET_MS);
    }
  });

  test('Kelvin workload_profiles and workload_profile_rules render without errors', async ({
    adminPage,
  }) => {
    test.skip(!hasRoleAuth('admin'), 'Admin auth credentials not configured.');
    const cluster = getClusterName();

    for (const scriptId of ['dx/shadow_profiles', 'dx/shadow_sbob']) {
      const result = await openLiveViewAndAssertHealthy(adminPage, cluster, scriptId);
      expect(result.domText.length, `${scriptId} should render DOM content`).toBeGreaterThan(0);
    }
  });

  test('ClickHouse forensic_db exposes 143 objects (72 tables + 71 views)', async () => {
    test.skip(!hasKubeconfig(), 'KUBECONFIG not set; skipping ClickHouse schema count check.');

    const raw = queryClickHouse(
      "SELECT engine IN ('View', 'MaterializedView', 'LiveView') AS is_view, count() FROM system.tables WHERE database = 'forensic_db' GROUP BY is_view ORDER BY is_view",
    );
    expect(raw, 'ClickHouse query returned null').not.toBeNull();

    const lines = (raw || '').trim().split('\n').filter(Boolean);
    let tables = 0;
    let views = 0;
    for (const line of lines) {
      const [isViewStr, countStr] = line.split('\t');
      const count = Number.parseInt(countStr || '0', 10);
      if (isViewStr === '0') tables = count;
      if (isViewStr === '1') views = count;
    }

    const total = tables + views;
    expect(tables, `Expected 72 base tables in forensic_db, got ${tables}`).toBeGreaterThanOrEqual(72);
    expect(views, `Expected 71 views in forensic_db, got ${views}`).toBeGreaterThanOrEqual(71);
    expect(total, `Expected 143 objects in forensic_db, got ${total}`).toBeGreaterThanOrEqual(143);
  });
});
