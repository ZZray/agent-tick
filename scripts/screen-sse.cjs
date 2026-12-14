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
    await page.route('**/api/sessions?archived=1&view=screen', async route => {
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
    await page.locator('.sm-edge-pill.returned').filter({hasText:'fix_bug'}).waitFor();
    await page.setViewportSize({width:1280,height:720});
    await page.waitForFunction(() => {
      const stage = document.querySelector('.cv-stage').getBoundingClientRect();
      return [...document.querySelectorAll('.cv-world>.cv-card')].every(el => {
        const r = el.getBoundingClientRect();
        return r.left >= stage.left && r.top >= stage.top && r.right <= stage.right && r.bottom <= stage.bottom;
      });
    });
    assert.match(await page.locator('.sm-focus').innerText(), /编码实现[\s\S]*验证测试/);
    assert.ok((await page.locator('.sm-node.current').boundingBox()).width >= 175);
    if (process.env.TICK_SCREEN_SHOT) {
      await page.waitForTimeout(750);
      await page.screenshot({path: process.env.TICK_SCREEN_SHOT.replace('.png','-retry.png')});
    }
    await page.keyboard.press('t');
    await page.locator('.cv-tasks-pop').waitFor();
    await page.keyboard.press('Escape');
    await page.locator('.cv-tasks-pop').waitFor({state: 'hidden'});
    await post(path + '/archive', {archived: true});
    await page.locator('.sm-node.current').waitFor({state:'hidden'});
    const summary = (await (await fetch(base + '/api/sessions?archived=1&view=screen')).json()).find(s => s.id === sid);
    assert.equal(summary.archiveProgress.total, 1);
    assert.deepEqual(summary.items, []);
    assert.ok(!summary.stateMachine);
    await page.locator('[data-cv="archive-toggle"]').click();
    await page.locator('[data-cv="read"]').click();
    await page.locator('.journey').waitFor();
    assert.equal((await (await fetch(base + path)).json()).archived, true);
    await page.keyboard.press('Escape');
    await page.locator('.journey').waitFor({state:'hidden'});
    await step('run_tests');
    await current('verify');
    assert.equal(await page.locator('.cv-rail, .scr-side').count(), 0);
    await page.locator('[data-cv="journey-toggle"]').click();
    await page.locator('.journey').waitFor();
    await page.locator('[data-cv="journey-toggle"]').click();
    await current('verify');
    // Long checklist: pinned reading stays put while SSE moves the active step.
    await post(path + '/archive', {archived:true});
    const longTask = await post('/api/sessions', {agent:'codex',title:'Journey SSE',
      items:Array.from({length:12},(_,i)=>({text:'Action '+(i+1),group:'Phase '+(1+Math.floor(i/4)),status:i===0?'doing':'todo'}))});
    const patchItem = async (n,status) => {
      const res = await fetch(base + '/api/sessions/' + longTask.id + '/items/' + n, {
        method:'PATCH',headers:{'content-type':'application/json'},body:JSON.stringify({status})
      });
      assert.ok(res.ok,await res.text());
    };
    const activePhase = page.locator('.jr-phase[data-current]');
    await page.locator('.monitor').getByText('Action 1',{exact:true}).waitFor();
    await page.locator('.monitor').getByText('Action 2',{exact:true}).waitFor();
    assert.equal(await page.locator('.journey').count(),0);
    await page.locator('[data-cv="journey-toggle"]').click();
    await activePhase.filter({hasText:'Phase 1'}).waitFor();
    await page.locator('.jr-phase').last().click();
    await patchItem(1,'done');
    await patchItem(5,'doing');
    await activePhase.filter({hasText:'Phase 2'}).waitFor();
    assert.equal(await page.locator('.jr-inspect h3').innerText(),'Phase 3');
    await page.locator('[data-cv="journey-latest"]').click();
    await page.locator('.jr-step[data-latest]').getByText('Action 5',{exact:true}).waitFor();
    await page.locator('[data-cv="journey-toggle"]').click();
    await page.locator('.monitor').getByText('Action 5',{exact:true}).waitFor();
    await patchItem(5,'blocked');
    await page.locator('.monitor.attention').waitFor();
    await patchItem(5,'doing');
    await page.locator('.monitor:not(.attention)').waitFor();
    await patchItem(1,'doing');
    await page.locator('.sm-edge-pill.returned').filter({hasText:'退回'}).waitFor();
    await page.locator('.monitor').getByText('Action 1',{exact:true}).waitFor();
    await patchItem(1,'done');
    await patchItem(5,'doing');
    await page.locator('.monitor').getByText('Action 5',{exact:true}).waitFor();
    assert.equal(await page.locator('.cv-edges g.returned').count(),1);
    assert.ok(!(await page.locator('.monitor').innerText()).includes('Phase 1'));
    await post('/api/sessions/' + longTask.id + '/archive',{archived:true});
    let rpc = 10;
    const call = async (name, args) => {
      assert.ok(validators.get(name)(args),name);
      const reply = await post('/mcp',{jsonrpc:'2.0',id:rpc++,method:'tools/call',params:{name,arguments:args}});
      assert.ok(reply.result && !reply.result.isError,JSON.stringify(reply).slice(0,350));
      return reply.result.content[0].text;
    };
    const created = await call('tick_start',{title:'Tick · 大屏任务联动',conversation_id:'screen-test',
      items:['# Batch',...Array.from({length:100},(_,i)=>({text:'Unit '+(i+1),status:i<90?'done':i===90?'doing':'todo'}))]});
    const session_id = created.match(/session_id: (s_\w+)/)[1];
    const card = page.locator('.sm-node.current:not([data-leaving])');
    await card.getByText('Unit 91',{exact:true}).waitFor();
    assert.equal(await card.locator('.sm-work').count(),6);
    assert.match(await card.innerText(),/已折叠前 88 步/);
    await call('tick_item',{session_id,n:91,status:'done'});
    await call('tick_item',{session_id,n:92,status:'doing'});
    await card.locator('.sm-work.doing').getByText('Unit 92').waitFor();
    await call('tick_item',{session_id,n:92,status:'done'});
    await call('tick_plan',{session_id,mode:'append',items:['# Release',{text:'Ship package',status:'doing'}]});
    await card.getByText('Ship package',{exact:true}).waitFor();
    await card.locator('.sm-node-head').click();
    await page.locator('[data-cv="detail-close"]').first().waitFor();
    await call('tick_plan',{session_id,mode:'replace',items:['# 交付验证',
      ...['清单同步','节点更新','回退路径'].map(text=>({text,status:'done'})),{text:'核对安装版本',status:'doing'}]});
    await card.getByText('核对安装版本',{exact:true}).waitFor();
    assert.equal(await page.locator('[data-cv="detail-close"]').count(),0);
    await page.locator('.sm-node').filter({hasText:'Ship package'}).waitFor({state:'detached'});
    await post(path + '/archive',{archived:false});
    await page.locator('.cv-list-btn').filter({hasText:'2'}).click();
    await page.locator('.cv-tasks-pop').getByText('任务总览').waitFor();
    assert.equal(await page.locator('.cv-tasks-pop .cv-list-progress').count(),2);
    await page.locator('.cv-tasks-pop').getByText(/核对安装版本/).waitFor();
    await page.locator('.cv-tasks-pop').getByText('75%',{exact:true}).waitFor();
    assert.equal(await page.locator('.cv-list-progress i[style="width:75%"]').count(),1);
    if (process.env.TICK_SCREEN_SHOT) await page.locator('.cv-tasks-pop').screenshot({path:process.env.TICK_SCREEN_SHOT+'.tasks.png',animations:'disabled'});
    await page.locator('.cv-pop-row[data-owner-id="'+sid+'"]').click();
    await page.locator('.cv-task-name').filter({hasText:'优化 Tick 悬浮窗'}).waitFor();
    await page.keyboard.press(']');
    await page.locator('.cv-task-name').filter({hasText:'Tick · 大屏任务联动'}).waitFor();
    await page.keyboard.press('[');
    await page.locator('.cv-task-name').filter({hasText:'优化 Tick 悬浮窗'}).waitFor();
    // Keep a different project active while MCP wakes the archived session.
    const mini = await browser.newPage({ viewport: {width: 360, height: 720} });
    mini.setDefaultTimeout(5000);
    await mini.goto(base + '/?view=float');
    const progress = mini.locator('.s[data-sid="'+session_id+'"] .s-prog');
    await progress.filter({hasText:'3/4'}).waitFor({state:'attached'});
    await post('/api/sessions/'+session_id+'/archive',{archived:true});
    await progress.waitFor({state:'detached'});
    await call('tick_item',{session_id,n:4,status:'doing',note:'恢复核验'});
    await progress.filter({hasText:'3/4'}).waitFor({state:'attached'});
    await page.locator('.cv-task-name').filter({hasText:'Tick · 大屏任务联动'}).waitFor();
    await page.locator('.monitor').getByText('核对安装版本',{exact:true}).waitFor();
    assert.equal(await page.locator('.cv-task-cnt').innerText(),'3/4');
    assert.match(await page.locator('.monitor').innerText(),/第 4 步/);
    await call('tick_item',{session_id,n:4,status:'done'});
    await progress.filter({hasText:'4/4'}).waitFor({state:'attached'});
    await page.locator('.cv-task-cnt').filter({hasText:'4/4'}).waitFor();
    await call('tick_finish',{session_id,summary:'Verified'});
    await page.locator('.cv-task-pill').filter({hasText:'完成'}).waitFor();
    assert.equal(await page.locator('.monitor').count(),0);
    await mini.close();
    await post(path + '/archive',{archived:true});
    await page.locator('.sm-node').first().waitFor({state:'detached'});
    console.log('MCP live 100 items, update, append, replace, finish OK');
    const samples = [
      ['Tick · 全屏任务状态机','运行时监控','核对任务切换与节点回退',45,54,'running'],
      ['桌面悬浮窗 · 多屏适配','视觉验收','确认高分屏文字效果',6,8,'waiting'],
      ['构建服务 · 安装包校验','签名','等待签名服务恢复',4,10,'blocked'],
      ['工作台 · 历史记录与搜索','索引','同步最近的任务记录',2,9,'running'],
      ['回归测试 · 长标题与小窗口下不同缩放比例的兼容性检查','窗口布局','复测 125% 缩放',11,12,'running'],
      ['周报 · 项目进展汇总','整理','核对本周变更',3,6,'paused']
    ].map(([title,group,text,done,total,status],i)=>({
      id:'s_list'+i,title,agent:'codex',status,createdAt:Date.now()-10000,updatedAt:Date.now(),
      items:Array.from({length:total},(_,k)=>({id:'i'+k,group,text:k===done?text:'步骤 '+(k+1),
        status:k<done?'done':k>done?'todo':status==='running'?'doing':'blocked'}))
    }));
    await page.route('**/api/sessions?archived=1&view=screen',r=>r.fulfill({json:samples}),{times:1});
    await page.reload();
    await page.locator('.cv-list-btn').filter({hasText:'6'}).click();
    const search = page.locator('.cv-task-search');
    await search.waitFor();
    for (const [width,height,colorScheme] of [[1440,900,'dark'],[840,660,'light']]) {
      await page.setViewportSize({width,height});
      await page.emulateMedia({colorScheme});
      await page.waitForTimeout(400);
      assert.ok(await page.locator('.scr-h').evaluate(el=>el.scrollWidth<=el.clientWidth+1));
      assert.ok(await page.locator('.cv-tasks-pop').evaluate(el=>el.getBoundingClientRect().bottom<=innerHeight));
      assert.ok(await page.locator('.cv-tasks-pop .cv-pop-list').evaluate(el=>el.scrollHeight<=el.clientHeight+1));
      assert.notEqual(await page.locator('.cv-tasks-pop .dep i').evaluate(el=>getComputedStyle(el).backgroundColor),
        await page.locator('.cv-tasks-pop .wait i').evaluate(el=>getComputedStyle(el).backgroundColor));
      if (process.env.TICK_SCREEN_SHOT) await page.screenshot({path:process.env.TICK_SCREEN_SHOT+'-'+colorScheme+'.png',
        clip:{x:0,y:0,width:Math.min(width,840),height:Math.min(height,740)}});
    }
    await search.fill('不存在的任务');
    await page.locator('.cv-task-empty').waitFor();
    await search.fill('安装包');
    assert.equal(await page.locator('.cv-tasks-pop .cv-pop-row:visible').count(),1);
    await search.press('ArrowDown');
    await page.keyboard.press('Enter');
    await page.locator('.cv-task-name').filter({hasText:'构建服务'}).waitFor();
    await page.keyboard.press('t');
    await search.waitFor();
    assert.equal(await search.inputValue(),'');
    await page.keyboard.press('Escape');
    await page.setViewportSize({width:1440,height:840});
    await page.reload();
    await post(path + '/archive',{archived:false});
    await current('verify');
    if (process.env.TICK_MONITOR_FIXTURE && process.env.TICK_SCREEN_SHOT) {
      const sample = JSON.parse(require('node:fs').readFileSync(process.env.TICK_MONITOR_FIXTURE,'utf8'));
      await page.route('**/api/sessions?archived=1&view=screen', r => r.fulfill({json:[sample]}),{times:1});
      await page.reload();
      await page.locator('.expanded-plan .sm-node.current .sm-work').first().waitFor();
      const reopened = sample.stateMachine.history?.some(h=>h.from==='done');
      for (const [width,height,colorScheme] of [[1280,720,'light'],[1600,900,'dark']]) {
        await page.setViewportSize({width,height});
        await page.emulateMedia({colorScheme});
        await page.waitForTimeout(1100);
        const focused = page.locator('.sm-node.current');
        const bound = sample.items.filter(it=>it.stateId === sample.stateMachine.current);
        assert.equal(await focused.locator('.sm-work').count(),Math.min(bound.length,6));
        assert.ok(await focused.evaluate(el=>{
          const r=el.getBoundingClientRect();
          return r.top>=document.querySelector('.monitor').getBoundingClientRect().bottom &&
            r.bottom<=document.querySelector('.sm-route').getBoundingClientRect().top && r.width>=320;
        }));
        assert.equal(await page.locator('.sm-node.terminal.visited').count(),0);
        if (reopened) {
          const arrow = page.locator('.returned .cv-base');
          assert.equal(await arrow.getAttribute('marker-end'),'url(#sm-return-arrow)');
          const pill = await page.locator('.sm-edge-pill.returned').boundingBox();
          assert.ok(pill && pill.y>= (await page.locator('.monitor').boundingBox()).y && pill.x>=0 && pill.x+pill.width<=width);
        }
        await page.screenshot({path:process.env.TICK_SCREEN_SHOT.replace('.png','-live-'+width+'.png')});
        await page.locator('.sm-route [data-cv="overview"]').click();
        await page.locator('.folded .sm-node.current').waitFor();
        if (reopened) await page.locator('.folded .sm-edge-pill.returned').waitFor();
        await page.waitForTimeout(850);
        await page.screenshot({path:process.env.TICK_SCREEN_SHOT.replace('.png','-overview-'+width+'.png')});
        assert.ok(await page.evaluate(() => {
          const top = document.querySelector('.scr-h').getBoundingClientRect().bottom;
          const bottom = document.querySelector('.cv-hud').getBoundingClientRect().top;
          return [...document.querySelectorAll('.cv-world>.cv-card')].every(el => {
            const r = el.getBoundingClientRect();
            return r.left>=0 && r.right<=innerWidth && r.top>=top && r.bottom<=bottom;
          });
        }));
        await page.locator('.sm-route [data-cv="overview"]').click();
        await page.locator('.expanded-plan .sm-node.current').waitFor();
      }
    }
    if (process.env.TICK_REVIEW_FIXTURE && process.env.TICK_SCREEN_SHOT) {
      const sample = JSON.parse(require('node:fs').readFileSync(process.env.TICK_REVIEW_FIXTURE, 'utf8'));
      await page.route('**/api/sessions/' + sample.id, r => r.fulfill({json:sample}));
      await page.route('**/api/sessions?archived=1&view=screen', r => r.fulfill({json:[sample]}));
      await page.reload();
      await page.locator('[data-cv="archive-toggle"]').click();
      await page.locator('[data-cv="read"]').click();
      await page.locator('.jr-step').first().waitFor();
      for (const [width,height,colorScheme] of [[1280,720,'light'],[1600,900,'dark'],[840,660,'light']]) {
        await page.setViewportSize({width,height});
        await page.emulateMedia({colorScheme});
        await page.waitForTimeout(400);
        assert.ok(await page.locator('.jr-phase[aria-pressed=true]').evaluate(el => {
          const r = el.getBoundingClientRect(), g = el.closest('.jr-grid').getBoundingClientRect();
          return r.top >= g.top - 1 && r.bottom <= g.bottom + 1;
        }));
        if (width >= 1280) assert.ok(await page.locator('.jr-steps').evaluate(el => el.scrollTop === 0));
        await page.screenshot({path:process.env.TICK_SCREEN_SHOT.replace('.png','-journey-'+width+'.png')});
      }
      await page.locator('[data-cv="proof"]').click();
      await page.locator('[data-cv="proof"][aria-pressed=true]').waitFor();
      assert.equal(await page.locator('.jr-step').count(), sample.items.filter(it => it.result && it.status !== 'skipped').length);
      if (sample.stateMachine?.history?.length) {
        await page.setViewportSize({width:1440,height:840});
        await page.locator('[data-cv="trace"]').click();
        await page.locator('.jr-trace').first().waitFor();
        assert.equal(await page.locator('.jr-trace').count(), sample.stateMachine.history.length);
        await page.waitForTimeout(500);
        assert.ok(await page.locator('.jr-trace').first().evaluate(el => el.getBoundingClientRect().height > 20 && el.parentElement.clientHeight > 100));
        await page.screenshot({path:process.env.TICK_SCREEN_SHOT.replace('.png','-trace.png')});
        await page.locator('button.jr-trace').first().click();
        await page.locator('.jr-step').first().waitFor();
      }
      await page.locator('.jr-phase').first().click();
      await page.locator('.jr-step').first().getByText(sample.items[0].text,{exact:true}).waitFor();
      await page.locator('[data-cv="journey-latest"]').click();
      await page.locator('.jr-step').last().getByText(sample.items.at(-1).text,{exact:true}).waitFor();
    }
    assert.deepEqual(errors, []);
    console.log(validators.size, 'MCP schemas, in-flight update, branch, retry, keyboard, archive and live recall OK');
  } finally {
    if (process.env.TICK_SCREEN_SHOT) {
      await page.waitForTimeout(750);
      await page.screenshot({path: process.env.TICK_SCREEN_SHOT});
    }
    await browser.close();
  }
}
run().catch(err => { console.error(err); process.exitCode = 1; });
