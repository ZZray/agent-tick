// Browser test fixture, invoked only by TestScreenBrowserSSE.
const assert = require('node:assert/strict');
const Ajv = require('ajv');
const { chromium } = require('playwright-core');
const [base, sid] = process.argv.slice(2);
const post = async (path, body) => {
  const res = await fetch(base + path, {
    method: 'POST',
    headers: { 'content-type': 'application/json', accept: 'application/json, text/event-stream' },
    body: JSON.stringify(body),
  });
  assert.ok(res.ok, await res.clone().text());
  return res.json();
};

async function run() {
  const listing = await post('/mcp', { jsonrpc: '2.0', id: 1, method: 'tools/list' });
  const ajv = new Ajv();
  const validators = new Map(listing.result.tools.map(t => [t.name, ajv.compile(t.inputSchema)]));
  assert.ok(validators.get('tick_list')({ include_archived: true, limit: 5 }));
  assert.ok(!validators.get('tick_list')({ limit: 0 }));
  assert.ok(!validators.get('tick_start')({ title: 'Invalid', state_machine: { initial: 'lost' } }));
  const browser = await chromium.launch({ executablePath: process.env.TICK_TEST_CHROME, headless: true });
  const page = await browser.newPage({ viewport: {width: 1440, height: 840} });
  const errors = [];
  page.on('pageerror', e => { errors.push(e); console.error(e); });
  page.setDefaultTimeout(6500);
  const path = '/api/sessions/' + sid;
  const current = id => page.locator('.sm-node.current[data-state-id="' + id + '"]').waitFor();
  const step = event => post(path + '/transition', { event });
  try {
    // Hold the first snapshot until a real transition has already crossed SSE.
    await page.route('**/api/sessions?archived=1', async route => {
      const response = await route.fetch();
      await step('start_impl');
      await route.fulfill({response});
    }, {times: 1});
    await page.goto(base + '/?view=screen');
    await current('impl');
    assert.equal(await page.locator('.sm-node').count(), 6);
    await step('run_tests');
    await current('verify');
    await step('fix_bug');
    await current('impl');
    await page.keyboard.press('t');
    await page.locator('.cv-tasks-pop').waitFor();
    await page.keyboard.press('Escape');
    await page.locator('.cv-tasks-pop').waitFor({state: 'hidden'});
    await post(path + '/archive', {archived: true});
    await page.locator('.sm-node.current').waitFor({state:'hidden'});
    await step('run_tests');
    await current('verify');
    assert.equal(await page.locator('.cv-rail, .scr-side').count(), 0);
    assert.deepEqual(errors, []);
    console.log(validators.size, 'MCP schemas, in-flight update, branch, retry, keyboard, archive and live recall OK');
  } finally {
    if (process.env.TICK_SCREEN_SHOT) await page.screenshot({path: process.env.TICK_SCREEN_SHOT});
    await browser.close();
  }
}
run().catch(err => { console.error(err); process.exitCode = 1; });
