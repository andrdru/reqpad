const { test, expect, createScenario, openScenario } = require('./fixtures');

test.describe('vars form', () => {
  test('menu above form, rows, comments, separators, enum and drag reorder', async ({ page, request }) => {
    const name = 'e2e-vars';
    const yaml = `vars:
  API_URL: http://127.0.0.1:9   # публичный API
  # --- окружение
  MODE: [dev, stage, prod]       # режим запуска
  # --- определено сценарием
  FILLED: 0                      # заполнится шагом
steps:
  first:
    script: |
      FILLED = 1
      assert "filled": FILLED == 1
  second:
    script: |
      assert "still filled": FILLED == 1
`;
    await createScenario(request, name, yaml);
    await openScenario(page, name);

    const menuBox = await page.locator('#btn-run').boundingBox();
    const formBox = await page.locator('#vars-form .field').first().boundingBox();
    expect(menuBox.y).toBeLessThan(formBox.y);

    const fields = page.locator('#vars-form .field');
    await expect(fields).toHaveCount(3);

    const boxes = [];
    for (let i = 0; i < 3; i += 1) {
      boxes.push(await fields.nth(i).boundingBox());
    }
    expect(boxes[0].width).toBeGreaterThan(500);
    expect(boxes[1].y).toBeGreaterThan(boxes[0].y);
    expect(boxes[2].y).toBeGreaterThan(boxes[1].y);

    const labelSpans = page.locator('#vars-form .field[data-var="API_URL"] label > span');
    await expect(labelSpans).toHaveCount(2);
    const display = await labelSpans.evaluateAll((els) => els.map((el) => getComputedStyle(el).display));
    expect(display).toEqual(['block', 'block']);
    await expect(labelSpans.nth(1)).toHaveText('публичный API');

    await expect(page.locator('.vars-separator-label')).toHaveText(['окружение', 'определено сценарием']);

    const select = page.locator('#var-MODE');
    await expect(select).toHaveJSProperty('tagName', 'SELECT');
    await expect(select.locator('option')).toHaveText(['dev', 'stage', 'prod']);
    await select.selectOption('stage');
    await expect(select).toHaveValue('stage');

    const separatorsBefore = await page.locator('.vars-separator').count();
    await page.click('#btn-add-separator');
    await expect(page.locator('.vars-separator')).toHaveCount(separatorsBefore + 1);

    await page.dragAndDrop(
      '#vars-form .vars-item:has(.field[data-var="FILLED"]) .vars-drag-handle',
      '#vars-form .vars-item:has(.field[data-var="API_URL"]) .field',
    );
    await expect(page.locator('#vars-form .field').first()).toHaveAttribute('data-var', 'FILLED');

    const detailResp = await request.get(`/api/scenarios/${name}`);
    expect(detailResp.status()).toBe(200);
    const detail = await detailResp.json();
    const varNames = detail.vars.filter((v) => !v.separator).map((v) => v.name);
    expect(varNames[0]).toBe('FILLED');
    expect(detail.vars.filter((v) => v.separator).length).toBe(separatorsBefore + 1);
  });

  test('mobile layout has no horizontal overflow and keeps menu above form', async ({ page, request }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    const name = 'e2e-mobile';
    const yaml = `vars:
  FIRST: one
  # --- блок
  SECOND: two
steps:
  s:
    script: |
      assert "ok": FIRST == "one"
`;
    await createScenario(request, name, yaml);
    await openScenario(page, name);

    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
    expect(overflow).toBeLessThanOrEqual(0);

    const menuBox = await page.locator('#btn-run').boundingBox();
    const formBox = await page.locator('#vars-form .field').first().boundingBox();
    expect(menuBox.y).toBeLessThan(formBox.y);
    await expect(page.locator('.vars-separator-label')).toHaveText(['блок']);
  });
});
