const http = require('node:http');
const { test, expect, createScenario, openScenario } = require('./fixtures');

function startMockServer() {
  return new Promise((resolve) => {
    const server = http.createServer((req, res) => {
      req.resume();
      req.on('end', () => {
        const body = Buffer.from(JSON.stringify({ ok: true, userId: 1 }));
        res.writeHead(201, { 'Content-Type': 'application/json', 'Content-Length': body.length });
        res.end(body);
      });
    });
    server.listen(0, '127.0.0.1', () => {
      resolve({ server, url: `http://127.0.0.1:${server.address().port}` });
    });
  });
}

test('YAML text log, logs timeline and copy buttons', async ({ page, request, context }) => {
  const mock = await startMockServer();

  try {
    await context.grantPermissions(['clipboard-read', 'clipboard-write']);

    const name = 'e2e-logs';
    const yaml = `vars:
  API_URL: ${mock.url}
steps:
  create:
    script: |
      curl -X POST \${API_URL}/items -H 'Content-Type: application/json' -d '{"name":"demo"}'
      assert "created": STATUS == 201
`;
    await createScenario(request, name, yaml);
    await openScenario(page, name);

    await page.click('#btn-run');
    await expect(page.locator('#run-status')).toHaveText('Готово: success');

    await page.click('#tab-logs');
    const logItem = page.locator('#log-list .log-item').first();
    await expect(logItem).toBeVisible();
    await logItem.click();

    await expect(page.locator('#log-timeline .step-card')).toHaveCount(2);
    const copyCurl = page.locator('#log-timeline button', { hasText: 'Копировать curl' });
    await expect(copyCurl).toBeVisible();
    await expect(page.locator('#log-timeline button', { hasText: 'Копировать тело' })).toBeVisible();

    await copyCurl.click();
    const clipboardCurl = await page.evaluate(() => navigator.clipboard.readText());
    expect(clipboardCurl).toContain(`curl -X POST ${mock.url}/items`);
    expect(clipboardCurl).toContain(`-d '{"name":"demo"}'`);

    await page.locator('#log-timeline button', { hasText: 'Копировать тело' }).click();
    const clipboardBody = await page.evaluate(() => navigator.clipboard.readText());
    expect(clipboardBody).toContain('"ok": true');

    await page.check('#log-raw-toggle');
    const raw = page.locator('#log-raw');
    await expect(raw).toBeVisible();
    const rawText = await raw.textContent();
    expect(rawText).toContain('command: |');
    expect(rawText).toContain('headers: |');
    expect(rawText).toContain('body: |');
    expect(rawText).toContain(`curl -X POST ${mock.url}/items`);
    expect(rawText).toContain('"ok": true');
    expect(rawText).not.toContain('\\"');
    expect(rawText).not.toContain('\\n');

    const logsResp = await request.get(`/api/scenarios/${name}/logs`);
    expect(logsResp.status()).toBe(200);
    const logs = await logsResp.json();
    expect(logs.logs.length).toBeGreaterThan(0);
    const file = logs.logs[0].file;
    expect(file.endsWith('.log')).toBe(true);

    const eventsResp = await request.get(`/api/scenarios/${name}/logs/${file}/events`);
    expect(eventsResp.status()).toBe(200);
    const eventsText = await eventsResp.text();
    expect(eventsText).toContain('"type":"request"');
    expect(eventsText).toContain('"type":"response"');
    expect(eventsText).toContain('"type":"run_done"');
  } finally {
    await new Promise((resolve) => mock.server.close(resolve));
  }
});
