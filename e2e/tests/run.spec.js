const { test, expect, createScenario, openScenario } = require('./fixtures');

test('run from selected step and step-by-step execution', async ({ page, request }) => {
  const name = 'e2e-run';
  const yaml = `vars:
  VALUE: initial
steps:
  one:
    script: |
      VALUE = "one"
      assert "one": VALUE == "one"
  two:
    script: |
      assert "two": VALUE == "one"
  three:
    script: |
      assert "three": VALUE == "one"
`;
  await createScenario(request, name, yaml);
  await openScenario(page, name);

  await page.fill('#var-VALUE', 'one');
  await page.selectOption('#run-start-step', 'two');
  await page.click('#btn-run');
  await expect(page.locator('#run-status')).toHaveText('Готово: success');
  await expect(page.locator('#timeline .step-card[data-step="one"]')).toHaveCount(0);
  await expect(page.locator('#timeline .step-card[data-step="two"]')).toHaveAttribute('data-status', 'done');
  await expect(page.locator('#timeline .step-card[data-step="three"]')).toHaveAttribute('data-status', 'done');

  await page.selectOption('#run-start-step', '');
  await page.click('#btn-run-step');
  await expect(page.locator('#btn-next')).toBeVisible();
  await expect(page.locator('#run-status')).toHaveText('Пауза после шага one');
  await expect(page.locator('#timeline .step-card[data-step="one"]')).toHaveAttribute('data-status', 'done');
  await expect(page.locator('#timeline .step-card[data-step="two"]')).toHaveCount(0);

  await page.click('#btn-next');
  await expect(page.locator('#run-status')).toHaveText('Пауза после шага two');
  await expect(page.locator('#timeline .step-card[data-step="two"]')).toHaveAttribute('data-status', 'done');

  await page.click('#btn-next');
  await expect(page.locator('#run-status')).toHaveText('Готово: success');
  await expect(page.locator('#btn-next')).toBeHidden();
  await expect(page.locator('#timeline .step-card[data-step="three"]')).toHaveAttribute('data-status', 'done');
});
