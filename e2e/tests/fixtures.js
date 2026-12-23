const { test: base, expect } = require('@playwright/test');

const test = base.extend({
  page: async ({ page }, use) => {
    const errors = [];
    page.on('pageerror', (err) => errors.push(`pageerror: ${err.message}`));
    page.on('console', (msg) => {
      if (msg.type() === 'error') errors.push(`console: ${msg.text()}`);
    });
    page.on('requestfailed', (req) => {
      errors.push(`requestfailed: ${req.method()} ${req.url()} ${req.failure()?.errorText || ''}`);
    });

    await use(page);

    expect(errors, 'browser console/network errors').toEqual([]);
  },
});

async function createScenario(request, name, yaml) {
  const resp = await request.post('/api/scenarios', { data: { name, yaml } });
  expect(resp.status(), await resp.text()).toBe(200);
}

async function openScenario(page, name) {
  await page.goto('/');
  await page.locator(`#scenario-list [data-scenario="${name}"]`).click();
  await expect(page.locator('#scenario-name')).toHaveText(name);
}

module.exports = { test, expect, createScenario, openScenario };
