import { defineConfig, devices } from '@playwright/test';

const baseURL = process.env.PX_UI_BASE_URL || 'https://work.soc.k8sstormcenter.com';

export default defineConfig({
  testDir: './specs',
  fullyParallel: false,
  workers: 1, // Sequential: Spec 3 toggles org-level /admin/org p2ScrubbingEnabled state.
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  timeout: 90_000,
  expect: {
    timeout: 30_000,
  },
  reporter: [
    ['list'],
    ['html', { open: 'never', outputFolder: 'playwright-report' }],
  ],
  use: {
    baseURL,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
    video: 'retain-on-failure',
    ignoreHTTPSErrors: process.env.PX_IGNORE_HTTPS_ERRORS === 'true',
  },
  projects: [
    {
      name: 'chromium',
      use: {
        ...devices['Desktop Chrome'],
      },
    },
  ],
});
