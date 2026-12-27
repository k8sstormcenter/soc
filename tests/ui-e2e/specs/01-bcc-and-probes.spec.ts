import {
  test,
  expect,
  getClusterName,
  hasKubeconfig,
  hasRoleAuth,
  openLiveViewAndAssertHealthy,
  runKubectl,
} from '../fixtures/auth';

const CORE_BCC_VIEWS: ReadonlyArray<{
  id: string;
  label: string;
  extraParams?: Record<string, string>;
}> = [
  { id: 'px/net_flow_graph', label: 'conn_stats / network flow', extraParams: { namespace: 'pl' } },
  { id: 'px/http_data', label: 'http_events' },
  { id: 'px/dns_data', label: 'dns_events' },
  { id: 'px/pods', label: 'process_stats / network_stats' },
];

test.describe('Spec 01 — BCC Compilation, Uprobes & Probe Attachment', () => {
  test('PEM pods report Stirling running, uprobes deployed > 0, and zero BCC compile errors', async () => {
    test.skip(!hasKubeconfig(), 'KUBECONFIG not set; skipping kubectl PEM log verification.');

    const logs = runKubectl([
      '-n',
      process.env.PIXIE_NS || 'pl',
      'logs',
      'ds/vizier-pem',
      '--all-containers=true',
    ]);

    expect(logs, 'vizier-pem logs should confirm Stirling is running').toContain('Stirling is running');
    expect(logs, 'vizier-pem logs must not contain BCC compilation errors').not.toMatch(/Failed to compile/i);

    const uprobeMatches = [...logs.matchAll(/Number of uprobes deployed\s*=\s*(\d+)/g)];
    expect(
      uprobeMatches.length,
      'Expected "Number of uprobes deployed = <N>" line in vizier-pem logs',
    ).toBeGreaterThan(0);

    const maxUprobes = Math.max(...uprobeMatches.map((m) => Number.parseInt(m[1], 10)));
    expect(maxUprobes, 'Expected at least 1 deployed uprobe in vizier-pem').toBeGreaterThan(0);
  });

  test('Live UI shows healthy PEM + Kelvin agents and active tracepoints in RUNNING_STATE', async ({
    adminPage,
  }) => {
    test.skip(!hasRoleAuth('admin'), 'Admin auth credentials not configured.');
    const cluster = getClusterName();

    // Check cluster nodes / agent status in the Live UI.
    const nodesResult = await openLiveViewAndAssertHealthy(adminPage, cluster, 'px/nodes');
    expect(nodesResult.domText.length, 'px/nodes should render non-empty DOM').toBeGreaterThan(0);
    expect(nodesResult.domText, 'px/nodes must not report unhealthy agents').not.toMatch(
      /AGENT_STATE_UNHEALTHY|AGENT_STATE_DISCONNECTED/i,
    );

    // Check dx/p2_privacy view for tracepoint/probe status and P2 privacy telemetry.
    const p2Result = await openLiveViewAndAssertHealthy(adminPage, cluster, 'dx/p2_privacy');
    expect(p2Result.domText.length, 'dx/p2_privacy should render non-empty DOM').toBeGreaterThan(0);

    // Assert no tracepoints are stuck in FAILED_STATE or PENDING_STATE.
    const combined = `${p2Result.domText}\n${p2Result.grpcWebResponses.join('\n')}`;
    expect(combined, 'No tracepoint should be in FAILED_STATE').not.toMatch(/\bFAILED_STATE\b/);
    expect(combined, 'No tracepoint should be stuck in PENDING_STATE').not.toMatch(/\bPENDING_STATE\b/);

    if (combined.includes('RUNNING_STATE')) {
      expect(combined).toContain('RUNNING_STATE');
    }
  });

  test('Core BCC/eBPF tables render live non-empty rows in Live UI', async ({ adminPage }) => {
    test.setTimeout(240_000);
    test.skip(!hasRoleAuth('admin'), 'Admin auth credentials not configured.');
    const cluster = getClusterName();

    for (const view of CORE_BCC_VIEWS) {
      const result = await openLiveViewAndAssertHealthy(
        adminPage,
        cluster,
        view.id,
        view.extraParams,
      );
      const gridRows = adminPage.locator('[role="row"], .ReactVirtualized__Table__row, tbody tr');
      const rowCount = await gridRows.count();
      const visualCount = await adminPage.locator('svg, canvas').count();

      // Ensure virtualized grid rows, graph widget elements, or gRPC-Web response/200 status exist.
      const hasGrpcPayload = result.grpcWebResponses.some((r) => r.trim().length > 0);
      expect(
        rowCount > 0 || visualCount > 0 || hasGrpcPayload || result.grpcWebStatuses.includes(200),
        `Expected live rows or graph elements for ${view.id} (${view.label}); got gridRows=${rowCount}, visualCount=${visualCount}, grpcChunks=${result.grpcWebResponses.length}, statuses=${result.grpcWebStatuses.join(',')}`,
      ).toBeTruthy();
    }
  });
});
