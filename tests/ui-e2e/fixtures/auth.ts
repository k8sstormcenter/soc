import { test as base, expect, Browser, BrowserContext, Page, Response } from '@playwright/test';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';

export type DataAccessRole = 'every_day_debug' | 'sensitive_data_access';

export interface RoleCredentials {
  label: 'admin' | 'debug';
  storageState?: string;
  email?: string;
  password?: string;
  apiKey?: string;
}

export interface LiveViewResult {
  scriptId: string;
  url: string;
  durationMs: number;
  grpcWebResponses: string[];
  grpcWebStatuses: number[];
  domText: string;
}

const DEFAULT_BASE_URL = 'https://work.soc.k8sstormcenter.com';

export const ERROR_PATTERNS: RegExp[] = [
  /Compiler error/i,
  /Script execution failed/i,
  /Failed to execute script/i,
  /Unknown identifier/i,
  /Table '[^']*' not found/i,
  /Cluster '[^']*' is disconnected/i,
  /Memory limit/i,
  /DEADLINE_EXCEEDED/i,
  /PERMISSION_DENIED/,
  /INTERNAL:/,
];

export function getBaseURL(): string {
  return (process.env.PX_UI_BASE_URL || DEFAULT_BASE_URL).replace(/\/+$/, '');
}

export function getClusterName(): string {
  return process.env.PX_CLUSTER_NAME || 'soc-e2e';
}

export function hasKubeconfig(): boolean {
  const kc = process.env.KUBECONFIG;
  return Boolean(kc && kc.trim().length > 0);
}

export function runKubectl(args: string[], stdin?: string): string {
  const bin = process.env.KUBECTL_BIN || 'kubectl';
  return execFileSync(bin, args, {
    input: stdin,
    encoding: 'utf8',
    stdio: ['pipe', 'pipe', 'pipe'],
    timeout: 60_000,
    maxBuffer: 64 * 1024 * 1024,
  });
}

function getRoleCredentials(label: 'admin' | 'debug'): RoleCredentials {
  if (label === 'admin') {
    return {
      label: 'admin',
      storageState: process.env.PX_ADMIN_STORAGE_STATE || undefined,
      email: process.env.PX_ADMIN_EMAIL || undefined,
      password: process.env.PX_ADMIN_PASSWORD || undefined,
      apiKey: process.env.PX_ADMIN_API_KEY || undefined,
    };
  }
  return {
    label: 'debug',
    storageState: process.env.PX_DEBUG_STORAGE_STATE || undefined,
    email: process.env.PX_DEBUG_EMAIL || undefined,
    password: process.env.PX_DEBUG_PASSWORD || undefined,
    apiKey: process.env.PX_DEBUG_API_KEY || undefined,
  };
}

export function hasRoleAuth(label: 'admin' | 'debug'): boolean {
  const creds = getRoleCredentials(label);
  if (creds.storageState && fs.existsSync(creds.storageState)) return true;
  if (creds.email && creds.password) return true;
  if (creds.apiKey) return true;
  return false;
}

/**
 * Returns true only when interactive browser session auth is configured
 * (storageState file or email+password), NOT API-key-only mode.
 * Pixie Cloud blocks API keys from mutating org RBAC / P2 scrubbing settings.
 */
export function hasInteractiveSessionAuth(label: 'admin' | 'debug'): boolean {
  const creds = getRoleCredentials(label);
  return Boolean(
    (creds.storageState && fs.existsSync(creds.storageState)) || (creds.email && creds.password),
  );
}

/**
 * Authenticates a Playwright BrowserContext using one of 3 strategies (in priority order):
 *  1. Storage state JSON file (`PX_{ADMIN,DEBUG}_STORAGE_STATE`)
 *  2. Ory Kratos password login at `/auth/password-login` (`PX_{ADMIN,DEBUG}_EMAIL` + `PASSWORD`)
 *  3. API-key browser interceptor (`PX_{ADMIN,DEBUG}_API_KEY`) injecting `pixie-api-key` + `x-csrf`
 */
async function createAuthenticatedContext(
  browser: Browser,
  creds: RoleCredentials,
): Promise<{ context: BrowserContext; page: Page; authMode: 'storageState' | 'password' | 'apiKey' }> {
  const baseURL = getBaseURL();

  // Strategy A: pre-authenticated storage state file
  if (creds.storageState && fs.existsSync(creds.storageState)) {
    const context = await browser.newContext({
      baseURL,
      storageState: creds.storageState,
      ignoreHTTPSErrors: process.env.PX_IGNORE_HTTPS_ERRORS === 'true',
    });
    const page = await context.newPage();
    return { context, page, authMode: 'storageState' };
  }

  // Strategy B: Ory Kratos UI password login at /auth/password-login
  if (creds.email && creds.password) {
    const context = await browser.newContext({
      baseURL,
      ignoreHTTPSErrors: process.env.PX_IGNORE_HTTPS_ERRORS === 'true',
    });
    const page = await context.newPage();
    await page.goto(`${baseURL}/auth/password-login`, { waitUntil: 'domcontentloaded' });

    const emailInput = page.locator(
      'input[name="identifier"], input[name="email"], input[type="email"]',
    ).first();
    const passwordInput = page.locator(
      'input[name="password"], input[type="password"]',
    ).first();

    await emailInput.waitFor({ state: 'visible', timeout: 30_000 });
    await emailInput.fill(creds.email);
    await passwordInput.fill(creds.password);

    const submitBtn = page.locator(
      'button[type="submit"], button:has-text("Log in"), button:has-text("Sign in")',
    ).first();
    await Promise.all([
      page.waitForURL((url) => !url.pathname.includes('/auth/password-login'), { timeout: 30_000 }),
      submitBtn.click(),
    ]);

    return { context, page, authMode: 'password' };
  }

  // Strategy C: API-key browser interceptor for ${baseURL}/api/**
  if (creds.apiKey) {
    const context = await browser.newContext({
      baseURL,
      ignoreHTTPSErrors: process.env.PX_IGNORE_HTTPS_ERRORS === 'true',
    });
    const apiKey = creds.apiKey;
    const apiPattern = `${baseURL}/api/**`;
    await context.route(apiPattern, async (route) => {
      const headers = {
        ...route.request().headers(),
        'pixie-api-key': apiKey,
        'x-csrf': route.request().headers()['x-csrf'] || 'playwright-ui-e2e',
      };
      await route.continue({ headers });
    });

    // Also attach headers to gRPC-Web ExecuteScript calls if routed outside /api/**
    await context.route('**/px.api.vizierpb.VizierService/**', async (route) => {
      const headers = {
        ...route.request().headers(),
        'pixie-api-key': apiKey,
        'x-csrf': route.request().headers()['x-csrf'] || 'playwright-ui-e2e',
      };
      await route.continue({ headers });
    });

    const page = await context.newPage();
    return { context, page, authMode: 'apiKey' };
  }

  throw new Error(
    `Missing authentication config for role "${creds.label}". Set one of: ` +
      `PX_${creds.label.toUpperCase()}_STORAGE_STATE, ` +
      `PX_${creds.label.toUpperCase()}_EMAIL + PX_${creds.label.toUpperCase()}_PASSWORD, or ` +
      `PX_${creds.label.toUpperCase()}_API_KEY.`,
  );
}

export type RoleFixtures = {
  adminContext: BrowserContext;
  adminPage: Page;
  debugContext: BrowserContext;
  debugPage: Page;
};

export const test = base.extend<RoleFixtures>({
  adminContext: async ({ browser }, use, testInfo) => {
    if (!hasRoleAuth('admin')) {
      testInfo.skip(true, 'Admin role auth credentials not configured.');
      return;
    }
    const creds = getRoleCredentials('admin');
    const { context } = await createAuthenticatedContext(browser, creds);
    await use(context);
    await context.close();
  },
  adminPage: async ({ adminContext }, use) => {
    const existing = adminContext.pages()[0];
    const page = existing || (await adminContext.newPage());
    await use(page);
  },
  debugContext: async ({ browser }, use, testInfo) => {
    if (!hasRoleAuth('debug')) {
      testInfo.skip(true, 'Debug role auth credentials not configured.');
      return;
    }
    const creds = getRoleCredentials('debug');
    const { context } = await createAuthenticatedContext(browser, creds);
    await use(context);
    await context.close();
  },
  debugPage: async ({ debugContext }, use) => {
    const existing = debugContext.pages()[0];
    const page = existing || (await debugContext.newPage());
    await use(page);
  },
});

export { expect };

/**
 * Navigates to `/admin/org`, locates the row containing "P2 Sensitive Data Scrubbing",
 * inspects the toggle button text ("Disable" = currently enabled, "Enable" = currently disabled),
 * clicks if the state does not match `enabled`, and waits for the `UpdateOrgSettings` GraphQL response.
 */
export async function setOrgP2ScrubbingViaUI(adminPage: Page, enabled: boolean): Promise<boolean> {
  const baseURL = getBaseURL();
  await adminPage.goto(`${baseURL}/admin/org`, { waitUntil: 'networkidle' });

  const row = adminPage.locator('tr', { hasText: 'P2 Sensitive Data Scrubbing' }).first();
  await expect(row).toBeVisible({ timeout: 30_000 });

  const button = row.locator('button').first();
  await expect(button).toBeVisible();
  await expect(button).toBeEnabled();

  const currentLabel = ((await button.textContent()) || '').trim().toLowerCase();
  const currentlyEnabled = currentLabel.includes('disable');

  if (currentlyEnabled === enabled) {
    return false;
  }

  const responsePromise = adminPage.waitForResponse(
    (resp: Response) => {
      if (!resp.url().includes('/api/graphql')) return false;
      const postData = resp.request().postData() || '';
      return postData.includes('UpdateOrgSettings');
    },
    { timeout: 30_000 },
  );

  await button.click();
  const resp = await responsePromise;
  expect(resp.status(), 'UpdateOrgSettings GraphQL HTTP status').toBeLessThan(400);
  const body = await resp.text();
  expect(body, 'UpdateOrgSettings GraphQL payload should not contain errors').not.toMatch(/"errors"\s*:/);

  const expectedBtnLabel = enabled ? /Disable/i : /Enable/i;
  await expect(button).toHaveText(expectedBtnLabel, { timeout: 15_000 });
  return true;
}

/**
 * Navigates to `/admin/users`, clicks the MUI `<Select>` labeled
 * `[aria-label="Data access role for ${userEmail}"]`, selects the requested role label,
 * and waits for the `UpdateUserPermissions` GraphQL response.
 */
export async function setUserDataAccessRoleViaUI(
  adminPage: Page,
  userEmail: string,
  role: DataAccessRole,
): Promise<void> {
  const baseURL = getBaseURL();
  await adminPage.goto(`${baseURL}/admin/users`, { waitUntil: 'networkidle' });

  const select = adminPage.locator(`[aria-label="Data access role for ${userEmail}"]`).first();
  await expect(select).toBeVisible({ timeout: 30_000 });
  await expect(select).toBeEnabled();

  const desiredLabel = role === 'every_day_debug' ? 'Every Day Debug' : 'Sensitive Data Access';
  const currentText = ((await select.textContent()) || '').trim();
  if (currentText.includes(desiredLabel)) {
    return;
  }

  const responsePromise = adminPage.waitForResponse(
    (resp: Response) => {
      if (!resp.url().includes('/api/graphql')) return false;
      const postData = resp.request().postData() || '';
      return postData.includes('UpdateUserPermissions');
    },
    { timeout: 30_000 },
  );

  await select.click();
  const option = adminPage.locator('[role="option"], li[role="option"]', { hasText: desiredLabel }).first();
  await expect(option).toBeVisible({ timeout: 10_000 });
  await option.click();

  const resp = await responsePromise;
  expect(resp.status(), 'UpdateUserPermissions GraphQL HTTP status').toBeLessThan(400);
  const body = await resp.text();
  expect(body, 'UpdateUserPermissions GraphQL payload should not contain errors').not.toMatch(/"errors"\s*:/);
  await expect(select).toContainText(desiredLabel, { timeout: 15_000 });
}

/**
 * Opens a Pixie Live View URL for the given cluster and script, waits for query execution
 * to settle (no active spinner, gRPC-Web `ExecuteScript` intercepted), and asserts zero
 * compiler, missing-table, memory, or deadline errors in DOM or response frames.
 */
export async function openLiveViewAndAssertHealthy(
  page: Page,
  clusterName: string,
  scriptId: string,
  extraParams?: Record<string, string>,
): Promise<LiveViewResult> {
  const baseURL = getBaseURL();
  const params = new URLSearchParams({
    script: scriptId,
    start_time: '-1h',
    ...(extraParams || {}),
  });
  const url = `${baseURL}/live/clusters/${encodeURIComponent(clusterName)}?${params.toString()}`;

  const grpcWebResponses: string[] = [];
  const grpcWebStatuses: number[] = [];
  const pendingReads: Promise<void>[] = [];

  const onResponse = (resp: Response) => {
    if (resp.url().includes('ExecuteScript')) {
      grpcWebStatuses.push(resp.status());
      pendingReads.push(
        resp
          .text()
          .then((text) => {
            grpcWebResponses.push(text);
          })
          .catch(() => {
            // Streaming/aborted responses may not expose a body after close.
          }),
      );
    }
  };

  page.on('response', onResponse);
  const startedAt = Date.now();
  try {
    // Register ExecuteScript listener BEFORE navigation so fast initial requests are never missed.
    const execRespPromise = page
      .waitForResponse((r) => r.url().includes('ExecuteScript'), { timeout: 15_000 })
      .catch(() => null);

    for (let attempt = 0; attempt < 2; attempt++) {
      try {
        await page.goto(url, { waitUntil: 'domcontentloaded', timeout: 60_000 });
        break;
      } catch (err) {
        const msg = err instanceof Error ? err.message : String(err);
        if (attempt === 0 && msg.includes('ERR_NETWORK_CHANGED')) {
          await page.waitForTimeout(1_000);
          continue;
        }
        throw err;
      }
    }

    if (grpcWebStatuses.length === 0) {
      await execRespPromise;
    }

    if (grpcWebStatuses.length === 0) {
      const reloadExecPromise = page
        .waitForResponse((r) => r.url().includes('ExecuteScript'), { timeout: 15_000 })
        .catch(() => null);
      await page.reload({ waitUntil: 'domcontentloaded', timeout: 60_000 });
      if (grpcWebStatuses.length === 0) {
        await reloadExecPromise;
      }
    }

    // Wait until the React Live UI shell has rendered non-empty text (prevents blank SPA reads).
    await expect
      .poll(async () => (await page.locator('body').innerText()).trim().length, {
        timeout: 30_000,
      })
      .toBeGreaterThan(20);

    // Wait for loading spinners to clear.
    const spinner = page.locator('.MuiCircularProgress-root, [data-testid="loading-spinner"]');
    await spinner
      .first()
      .waitFor({ state: 'hidden', timeout: 15_000 })
      .catch(() => {
        // If no spinner ever appeared, continue.
      });

    // Allow React data grid to flush final rows after stream completion.
    await page.waitForTimeout(1_000);
  } finally {
    page.off('response', onResponse);
    await Promise.allSettled(pendingReads);
  }

  const durationMs = Date.now() - startedAt;
  const domText = await page.locator('body').innerText();

  // Check for fatal error banners in visible UI text.
  const errorCheckTargets = [
    { source: `DOM (${scriptId})`, text: domText },
    ...grpcWebResponses.map((body, idx) => ({
      source: `ExecuteScript[${idx}] (${scriptId})`,
      text: body,
    })),
  ];

  const foundErrors: string[] = [];
  for (const target of errorCheckTargets) {
    for (const pattern of ERROR_PATTERNS) {
      const match = target.text.match(pattern);
      if (match) {
        foundErrors.push(`${target.source}: matched ${pattern} ("${match[0]}")`);
      }
    }
  }

  expect(
    foundErrors,
    `Live view ${scriptId} reported errors at ${url}:\n${foundErrors.join('\n')}`,
  ).toEqual([]);

  return {
    scriptId,
    url,
    durationMs,
    grpcWebResponses,
    grpcWebStatuses,
    domText,
  };
}

/**
 * Helper to query ClickHouse forensic_db directly via kubectl when KUBECONFIG is configured.
 * Returns null when KUBECONFIG is not set so tests can skip or fall back cleanly.
 */
export function queryClickHouse(sql: string): string | null {
  if (!hasKubeconfig()) return null;
  const ns = process.env.CLICKHOUSE_NS || 'clickhouse';
  let pod = process.env.CLICKHOUSE_POD || '';
  if (!pod) {
    try {
      pod = runKubectl([
        '-n',
        ns,
        'get',
        'pods',
        '-l',
        'clickhouse.altinity.com/chi=forensic-soc-db',
        '-o',
        'jsonpath={.items[0].metadata.name}',
      ]).trim();
    } catch {
      pod = 'chi-forensic-soc-db-soc-cluster-0-0-0';
    }
  }
  return runKubectl([
    'exec',
    '-i',
    '-n',
    ns,
    pod,
    '--',
    'clickhouse-client',
    '--format=TabSeparated',
    '--query',
    sql,
  ]);
}
