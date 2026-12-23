const { test, expect, createScenario, openScenario } = require('./fixtures');

test('drag-and-drop reorder of steps in editor and save', async ({ page, request }) => {
  const name = 'e2e-editor';
  const yaml = `vars:
  X: 1
steps:
  one:
    script: |
      echo one
  two:
    script: |
      echo two
  three:
    script: |
      echo three
`;
  await createScenario(request, name, yaml);
  await openScenario(page, name);

  await page.click('#tab-editor');
  const cards = page.locator('#editor-steps .editor-step-card');
  await expect(cards).toHaveCount(3);

  await page.dragAndDrop(
    '#editor-steps .editor-step-card[data-step="two"] .editor-step-handle',
    '#editor-steps .editor-step-card[data-step="one"] .card-header',
  );
  await expect(cards.first()).toHaveAttribute('data-step', 'two');

  await page.click('#btn-save-editor');
  await expect(page.locator('#toast')).toContainText('Сценарий сохранён');

  const detailResp = await request.get(`/api/scenarios/${name}`);
  expect(detailResp.status()).toBe(200);
  const detail = await detailResp.json();
  expect(detail.steps.map((s) => s.name)).toEqual(['two', 'one', 'three']);
});
