const { defineConfig, devices } = require('@playwright/test');

const port = process.env.REQPAD_E2E_PORT || '18123';
const baseURL = `http://127.0.0.1:${port}`;

module.exports = defineConfig({
  testDir: './tests',
  timeout: 30000,
  fullyParallel: false,
  workers: 1,
  reporter: 'line',
  use: {
    baseURL,
    trace: 'retain-on-failure',
  },
  projects: [
    {
      name: 'chromium',
      use: { ...devices['Desktop Chrome'], viewport: { width: 1400, height: 1200 } },
    },
  ],
  webServer: {
    command: 'exec node start-server.mjs',
    url: `${baseURL}/api/scenarios`,
    reuseExistingServer: false,
    timeout: 60000,
    gracefulShutdown: { signal: 'SIGTERM', timeout: 5000 },
    env: { REQPAD_E2E_PORT: port },
  },
});
