const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const TickStateMachine = require('./state-machine.js');
const html = fs.readFileSync(process.env.TICK_HTML || path.join(__dirname, 'index.html'), 'utf8');
const source = html.slice(html.indexOf('// 会话树与归档：'), html.indexOf('// 共享归档结束。')) + html.slice(html.indexOf('const CV_GAP'), html.indexOf('// 面板设置留在侧栏 morph 之外'));
const MIN = 60000;
const NOW = 100 * MIN;

test('live phase displays 2/4, active work and the next step without marking a reopened terminal reached', () => {
  const task = {id:'rt',title:'Monitor',agent:'codex',status:'running',updatedAt:NOW,items:
    ['done','done','doing','todo'].map((status,i)=>({id:'i'+i,stateId:'a',text:'work-'+i,status,group:'Phase'})),
    stateMachine:{source:'derived',initial:'a',current:'a',states:[{id:'a',label:'Phase',kind:'initial'},{id:'done',label:'Finish',kind:'terminal'}],
      transitions:[{from:'a',to:'done',event:'finish'}],history:[{at:NOW,from:'done',to:'a',event:'sync'}]}};
  const ctx=screen([task]);ctx.renderScreen();
  assert.equal((ctx.markup.match(/class="sm-work /g)||[]).length,4);
  assert.match(ctx.markup,/sm-node-count num">2\/4/);
  assert.match(ctx.markup,/sm-node future terminal/);
  assert.match(ctx.markup,/sm-work doing/);
  assert.match(ctx.markup,/sm-work todo/);
  assert.match(ctx.markup,/下一步[\s\S]*work-3/);
});

test('folded overview routes adjacent rows down and alternates direction', () => {
  const ctx=screen();
  assert.equal(ctx.cvFoldColumns(24,1280,720),6);
  const rect=(x,y)=>({x,y,w:182,h:74});
  assert.equal(ctx.cvFoldEdge(rect(0,0),rect(216,0)).d,'M182 37 L214 37');
  assert.equal(ctx.cvFoldEdge(rect(216,0),rect(216,101)).d,'M307 74 L307 99');
  assert.equal(ctx.cvFoldEdge(rect(216,101),rect(0,101)).d,'M216 138 L184 138');
});

test('journey preserves returns, stable selection, explicit results and escaped evidence', () => {
  const ctx = screen();
  const task = {id:'q',title:'Task',status:'running',items:[
    {id:'a',group:'Plan',text:'Plan',status:'done'},
    {id:'b',group:'Build',text:'Test',status:'done',result:'failed',evidence:'<script>'},
    {id:'c',group:'Plan',text:'Return',status:'doing'},
    {id:'d',group:'Plan',text:'Skip',status:'skipped',result:'passed'},
  ]};
  assert.deepEqual(plain(ctx.cvPhases(task).phases.map(p => p.key)), ['a','b','c']);
  assert.equal(ctx.cvPhases(task).focus.key, 'c');
  assert.match(ctx.cvJourney(task),/50%/);
  assert.doesNotMatch(ctx.cvJourney(task),/class="pass"/);
  ctx.cvJourneyClick({dataset:{cv:'phase',ownerId:'q',phase:'b'}});
  assert.match(ctx.cvJourney(task), /&lt;script>/);
  ctx.cvJourneyClick({dataset:{cv:'proof',ownerId:'q'}});
  assert.equal((ctx.cvJourney(task).match(/class="jr-step /g)||[]).length,1);
});

test('long checklists and explicit branches both open on the live graph', () => {
  const task = {id:'q',title:'Task',agent:'codex',createdAt:NOW,updatedAt:NOW,status:'running',items:
    Array.from({length:11},(_,i) => ({id:'i'+i,text:'item '+i,status:i === 6 ? 'doing' : 'todo'}))};
  const ctx = screen([task]);
  ctx.renderScreen();
  assert.match(ctx.markup,/class="cv-world/);
  assert.doesNotMatch(ctx.markup,/class="journey"/);
  ctx.cvJourneyClick({dataset:{cv:'journey-toggle',ownerId:'q'}});
  ctx.renderScreen();
  assert.match(ctx.markup,/class="journey"/);
  assert.equal(ctx.cvPhases(task).focus.start,5);
  ctx.cvJourneyClick({dataset:{cv:'journey-toggle',ownerId:'q'}});
  ctx.renderScreen();
  assert.match(ctx.markup,/class="cv-world/);
  const sm = {source:'explicit',initial:'a',current:'b',states:[{id:'a',label:'A',kind:'initial'},{id:'b',label:'B',kind:'active'}],transitions:[{from:'a',to:'b',event:'next'}]};
  const branched = screen([{...task,stateMachine:sm}]);
  branched.renderScreen();
  assert.doesNotMatch(branched.markup,/class="journey"/);
});

test('history uses only recorded moves and maps reopen to the destination phase', () => {
  const ctx = screen();
  const task = {id:'q',status:'done',items:[{id:'i',stateId:'a',text:'Fix',status:'done'}],stateMachine:{
    states:[{id:'end',kind:'terminal',label:'Done'},{id:'a',label:'Work'}],
    history:[{from:'end',to:'a',event:'restart',at:NOW}]}};
  ctx.cvJourneyClick({dataset:{cv:'trace',ownerId:'q'}});
  const html = ctx.cvJourney(task);
  assert.match(html,/data-reopen.*data-phase="i"/);
  assert.equal((html.match(/class="jr-trace"/g)||[]).length,1);
});
function screen(sessions = []) {
  const byId = new Map(sessions.map(s => [s.id, s]));
  const ctx = {
    TickStateMachine,
    document: { querySelector: () => null, querySelectorAll: () => [], documentElement: {} },
    innerWidth: 1920, innerHeight: 1200,
    store: { get: (_, d) => d, set: () => {} },
    visible: () => sessions.filter(s => !s.archived), now: () => NOW, MIN,
    isChild: s => !!s.parentId && byId.has(s.parentId) && !byId.get(s.parentId).archived,
    childrenOf: s => sessions.filter(c => c.parentId === s.id && !c.archived), SCREEN: true,
    isWaiting: s => ['waiting', 'blocked'].includes(s.status),
    waitingForUser: s => s.status === 'waiting',
    firstLine: s => String(s || '').split('\n')[0],
    progress: s => ({done:(s.items || []).filter(it=>it.status==='done'||it.status==='skipped').length,total:(s.items || []).length}),
    STATUS: {running:'进行中',planning:'写清单',waiting:'等你',blocked:'等依赖',paused:'待续',done:'完成'},
    isEnded: s => ['done', 'failed', 'cancelled'].includes(s.status),
    isDormant: s => s.status === 'running' && s.updatedAt < NOW - 30 * MIN,
    lastSign: s => s.updatedAt,
    byOrder: (a, b) => b.createdAt - a.createdAt,
    tr: s => String(s ?? ''),
    agentOf: a => ({ name: a || 'Agent', mark: (a || 'Ag').slice(0, 2), color: '#4cb782' }),
    sicon: k => `<svg class="ic ${k || ''}"></svg>`,
    elapsed: () => 0,
    sessionRow: s => `<div class="s" data-sid="${s.id}">${s.title}</div>`, sweeper: () => () => false, short: () => '1m',
    itemsToday: () => 3, S: { conn: 'live', sessions: byId, open: new Set() },
    root: { querySelector: () => null }, RM: { matches: true }, EASE_OUT: 'ease-out', EN: false, Date,
    morph: (_, markup) => { ctx.markup = markup; return []; }, settle: () => {}, schedule: () => {},
    esc: s => String(s ?? '').replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('"', '&quot;'),
    IC: { logo: '', chev: '', x: '×' }, scrTimeOverride: null,
    setTimeout: () => 0, clearTimeout: () => {},
  };
  vm.createContext(ctx);
  vm.runInContext(source, ctx);
  vm.runInContext('CV.overview=false', ctx);
  ctx.run = code => vm.runInContext(code, ctx);
  ctx.flowing = node => { ctx.flowNode = node; return ctx.run('cvFlowing(flowNode)'); };
  return ctx;
}
const plain = v => JSON.parse(JSON.stringify(v)); // vm 里造出来的对象原型不同，比较前先转成本地对象
const overlap = (a, b) => a.x < b.x + b.w && a.x + a.w > b.x && a.y < b.y + b.h && a.y + a.h > b.y;
const apart = (a, b) => a.x + a.w + 24 <= b.x || b.x + b.w + 24 <= a.x || a.y + a.h + 24 <= b.y || b.y + b.h + 24 <= a.y; // 至少隔一个间距

function screenEvents(ctx) {
  const listeners = new Map(), intervals = [];
  ctx.document.documentElement = { dataset: {}, classList: { add() {}, remove() {} }, setPointerCapture() {} };
  ctx.document.addEventListener = (name, fn) => { const callbacks = listeners.get(name) || []; callbacks.push(fn); listeners.set(name, callbacks); };
  ctx.addEventListener = () => {};
  ctx.setInterval = (fn, ms) => { intervals.push({ fn, ms }); };
  ctx.requestAnimationFrame = fn => fn();
  ctx.window = { tickScreenClose: () => { ctx.closed = true; } };
  ctx.cvApply = () => {};
  ctx.startScreen();
  return { intervals, fire(name, extra = {}) { const event = { target: { closest: () => null }, preventDefault() {}, stopPropagation() {}, detail: 0, ...extra }; for (const fn of listeners.get(name) || []) fn(event); return event; } };
}

test('canvas HUD keeps common controls below the canvas and top header holds task & archive capsules with zero side rail', () => {
  const task = { id: 'a', title: '<Task> ' + 'long title '.repeat(30), status: 'running', updatedAt: NOW, items: [{ id: 'i', text: 'now', status: 'doing' }] };
  const archived = { id: 'arch1', title: 'Archived Work', status: 'done', archived: true, updatedAt: NOW - 5 * MIN, items: [] };
  const ctx = screen([task, archived]); ctx.renderScreen();
  const header = ctx.markup.match(/<header class="scr-h">([\s\S]*?)<\/header>/)[1];
  assert.doesNotMatch(ctx.markup, /scr-side|cv-rail/, 'zero permanent left-sidebar DOM on the big screen');
  assert.match(header, /class="cv-task-pill" data-cv="tasks-toggle"[^>]*data-tip="&lt;Task>/);
  assert.match(header, /class="cv-archive-pill" data-cv="archive-toggle"[\s\S]*>1<\/b>/);
  assert.match(header, /<b class="num">0%<\/b>总进度/);
  assert.match(header, /scr-kpi zero[^>]*data-tip="没有要你处理的"><b class="num">0<\/b>等你/, 'zero waits keep the same number rhythm and explain themselves in the tip');
  assert.match(header, /scr-clk[\s\S]*data-scr-clk[\s\S]*data-scr-date/, 'time and date stay in the top-right header');
  assert.match(ctx.markup, /<main class="scr-main">\s*<header class="scr-h">[\s\S]*<div class="cv-stage">/, 'full-viewport canvas shell without left sidebar');
  assert.doesNotMatch(header, /cv-tools|data-cv="(out|in|arrange|overview|direction)"/);
  assert.match(ctx.markup, /class="cv-hud"/);
  for (const action of ['out', 'reset-zoom', 'in', 'fit', 'follow', 'minimap', 'more']) assert.match(ctx.markup, new RegExp(`data-cv="${action}"`));
  assert.doesNotMatch(ctx.markup, /class="cv-more"/);
  ctx.run('CV.more=true'); ctx.renderScreen();
  assert.match(ctx.markup, /class="cv-more"/);
  for (const action of ['overview', 'direction', 'arrange']) assert.match(ctx.markup, new RegExp(`data-cv="${action}"`));
});

test('mini-map projects the readable viewport through the exact camera inverse and includes off-screen nodes', () => {
  const ctx = screen(), view = { x: 350, y: -70, z: 1.25 }, area = { x: 116, y: 96, w: 1250, h: 700 };
  const node = { x: -4000, y: 2800, w: 380, h: 220 };
  const { viewport, bounds } = plain(ctx.cvMapGeometry([node], view, area));
  assert.deepEqual(viewport, { x: (116 - 350) / 1.25, y: (96 + 70) / 1.25, w: 1000, h: 560 });
  for (const r of [node, viewport]) assert.ok(r.x >= bounds.x + 40 && r.y >= bounds.y + 40 && r.x + r.w <= bounds.x + bounds.w - 40 && r.y + r.h <= bounds.y + bounds.h - 40);
  for (const b of [{ x: -10, y: 30, w: 1000, h: 100 }, { x: -10, y: 30, w: 100, h: 1000 }]) {
    const rect = { left: 70, top: 80, width: 200, height: 120 }, scale = Math.min(200 / b.w, 120 / b.h);
    const point = { x: b.x + b.w * .3, y: b.y + b.h * .65 };
    const clientX = rect.left + (rect.width - b.w * scale) / 2 + (point.x - b.x) * scale;
    const clientY = rect.top + (rect.height - b.h * scale) / 2 + (point.y - b.y) * scale;
    const mapped = plain(ctx.cvMapPoint(clientX, clientY, rect, b));
    assert.ok(Math.abs(mapped.x - point.x) < 1e-9 && Math.abs(mapped.y - point.y) < 1e-9, 'both horizontal and vertical SVG letterboxing are removed');
  }
});

test('safe viewport avoids the HUD and details while narrow layouts keep a scrollable toolbar available', () => {
  const ctx = screen();
  const flags = new Set(), hud = { offsetHeight: 170, offsetWidth: 282, style: {}, toggleAttribute: (name, on) => on ? flags.add(name) : flags.delete(name) };
  const detail = { offsetWidth: 470, style: {} }, stage = { getBoundingClientRect: () => ({ left: 240, top: 66, width: 1672, height: 1126 }) };
  ctx.document.querySelector = s => ({ '.cv-hud': hud, '.cv-detail': detail, '.cv-stage': stage })[s] || null;
  ctx.document.querySelectorAll = () => [detail]; ctx.cvHudLayout();
  assert.equal(hud.style.right, '494px', 'the toolbar sits inside the canvas panel, left of the details pane');
  assert.deepEqual(plain(ctx.cvViewport()), { x: 256, y: 82, w: 1672 - 16 - 498, h: 1126 - 16 - 198 }, 'the readable area is the canvas panel minus details and toolbar');
  assert.deepEqual([ctx.run('CV.sx'), ctx.run('CV.sy')], [240, 66], 'the world layer is offset by the panel origin');
  ctx.run('CV.view={x:300,y:200,z:1}'); assert.equal(ctx.run('cvTransform()'), 'translate(60px,134px) scale(1)', 'CV.view stays in window coordinates');
  const narrow = w => { stage.getBoundingClientRect = () => ({ left: 60, top: 66, width: w, height: 600 }); ctx.cvHudLayout(); };
  narrow(684); assert.equal(hud.style.maxWidth, '178px'); assert.equal(flags.has('data-compact'), true);
  narrow(560); assert.equal(hud.style.maxWidth, '72px'); assert.equal(flags.has('data-obscured'), false);
  assert.match(html, /\.cv-tool-row\{[^}]*overflow-x:auto/);
  assert.doesNotMatch(html, /\.cv-hud\[data-obscured\]/);
});

test('task and archive header popovers toggle transiently, support T / [ / ] / Esc shortcuts, and preserve canvas coordinates', async () => {
  const tasks = ['a', 'b', 'c'].map((id, i) => ({ id, status: 'running', title: `${id} root`, updatedAt: NOW, createdAt: i, items: [{ id: 'x', text: `${id} now`, status: 'doing' }] }));
  const archived = { id: 'z', status: 'done', archived: true, title: 'archived one', updatedAt: NOW - 3 * MIN, createdAt: -1, items: [] };
  const ctx = screen([...tasks, archived]), events = screenEvents(ctx);
  let recallResp = { sessions: [{ ...archived, archived: false }] };
  ctx.fetch = async (url, init) => {
    ctx.lastFetch = { url, init };
    return { ok: true, json: async () => recallResp };
  };
  ctx.ingest = s => ctx.S.sessions.set(s.id, s);
  ctx.run("CV.focusSid='a'"); ctx.renderScreen();
  assert.doesNotMatch(ctx.markup, /cv-tasks-pop|cv-archived-pop/);
  events.fire('keydown', { key: 't' });
  assert.equal(ctx.run('CV.tasksOpen'), true);
  ctx.renderScreen();
  assert.match(ctx.markup, /class="cv-pop cv-tasks-pop"[\s\S]*data-cv="root" data-owner-id="a" aria-pressed="true"/);
  events.fire('keydown', { key: 'Escape' });
  assert.equal(ctx.run('CV.tasksOpen'), false);
  assert.equal(ctx.closed, undefined, 'Escape closes transient popovers before closing the screen');
  events.fire('click', { target: { closest: s => s === '[data-cv]' ? { dataset: { cv: 'archive-toggle' } } : null } });
  assert.equal(ctx.run('CV.archivedOpen'), true);
  ctx.renderScreen();
  assert.match(ctx.markup, /class="cv-pop cv-archived-pop"[\s\S]*data-cv="recall" data-owner-id="z"/);
  events.fire('click', { target: { closest: s => s === '[data-cv]' ? { dataset: { cv: 'recall', ownerId: 'z' } } : null } });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(ctx.run('ARCHIVE.error'), '');
  assert.equal(ctx.lastFetch.url, '/api/sessions/z/archive');
  assert.deepEqual(JSON.parse(ctx.lastFetch.init.body), { archived: false });
  assert.equal(ctx.run('CV.recallBanner.id'), 'z');

  ctx.run(`CV.pos=new Map([['a',{x:0,y:0}],['b',{x:0,y:400}],['c',{x:0,y:800}]])`);
  const positions = plain(ctx.run('[...CV.pos]'));
  ctx.run("CV.focusSid='a'");
  const order = [']', ']', '['].map(key => { events.fire('keydown', { key }); return ctx.run('CV.focusSid'); });
  assert.deepEqual(order, ['b', 'c', 'b']);
  assert.deepEqual(plain(ctx.run('[...CV.pos]')), positions);
});

test('state machine nodes show stage kind, step progress and detail transition history safely', () => {
  const owner = {
    id: 'p',
    title: '状态机验收',
    status: 'running',
    updatedAt: NOW,
    items: [
      { id: 'i1', stateId: 'init', text: '环境检查', status: 'done' },
      { id: 'i2', stateId: 'verify', text: '调用 <FFT> 验证', status: 'doing' },
    ],
    stateMachine: {
      initial: 'init',
      current: 'verify',
      source: 'explicit',
      states: [
        { id: 'init', label: '初始化', kind: 'initial' },
        { id: 'verify', label: '验证阶段', kind: 'normal' },
        { id: 'done', label: '交付完成', kind: 'terminal' },
      ],
      transitions: [
        { from: 'init', to: 'verify', event: 'ready' },
        { from: 'verify', to: 'init', event: 'retry' },
        { from: 'verify', to: 'done', event: 'pass' },
      ],
      history: [{ at: NOW - 1000, from: 'init', to: 'verify', event: 'ready', note: 'all env ok' }],
    },
  };
  const ctx = screen([owner]); ctx.renderScreen();
  const stateNodes = [...ctx.run('CV.nodes.values()')].filter(n => n.nodeType === 'state');
  assert.equal(stateNodes.length, 3);
  const currentCard = ctx.cvStateNodeCard(stateNodes.find(n => n.stateId === 'verify'));
  assert.match(currentCard, /sm-node.*current/);
  assert.match(currentCard, /调用 &lt;FFT> 验证/);
  assert.doesNotMatch(currentCard, /<FFT>/);
  assert.match(ctx.cvCard(owner), /状态机契约/);
  ctx.run("CV.detail={id:'p:sm:verify',children:false}");
  const detail = ctx.cvDetailHtml();
  assert.match(detail, /class="sm-history"/);
  assert.match(detail, /<code>ready<\/code><span>init → verify · all env ok/);
});

test('menu dismissal, mini-map preference and 100-percent reset preserve node coordinates and camera contracts', () => {
  const ctx = screen(), events = screenEvents(ctx);
  ctx.run("CV.view={x:200,y:150,z:1.6};CV.pos.set('hand',{x:90,y:120})");
  const click = action => events.fire('click', { target: { closest: selector => selector === '[data-cv]' ? { dataset: { cv: action } } : selector === '.cv-tools' ? {} : null } });
  click('more'); assert.equal(ctx.run('CV.more'), true);
  events.fire('keydown', { key: 'Escape' }); assert.equal(ctx.run('CV.more'), false); assert.equal(ctx.closed, undefined);
  click('more'); events.fire('click'); assert.equal(ctx.run('CV.more'), false);
  const view = plain(ctx.run('CV.view')), positions = plain(ctx.run('[...CV.pos]'));
  click('minimap'); assert.equal(ctx.run('CV.minimap'), false); assert.deepEqual(plain(ctx.run('CV.view')), view);
  const a = ctx.cvViewport(), center = { x: a.x + a.w / 2, y: a.y + a.h / 2 };
  click('reset-zoom'); const reset = plain(ctx.run('CV.view')); assert.equal(reset.z, 1);
  assert.equal((center.x - reset.x) / reset.z, (center.x - view.x) / view.z);
  assert.equal((center.y - reset.y) / reset.z, (center.y - view.y) / view.z);
  assert.deepEqual(plain(ctx.run('[...CV.pos]')), positions); assert.equal(ctx.run('CV.follow'), true); assert.equal(ctx.run('cvFollowing()'), false, 'manual zoom pauses following without turning the switch off');
  ctx.store.get = () => ({ minimap: false }); ctx.cvLoad(); assert.equal(ctx.run('CV.minimap'), false);
  ctx.store.get = () => ({}); ctx.cvLoad(); assert.equal(ctx.run('CV.minimap'), true);
});

test('mini-map click, drag and arrow navigation change only the camera at its existing zoom', () => {
  const ctx = screen(), events = screenEvents(ctx), attrs = new Set();
  const rect = { left: 40, top: 60, width: 200, height: 120 };
  const map = { querySelector: () => ({ getBoundingClientRect: () => rect }), setAttribute: n => attrs.add(n), removeAttribute: n => attrs.delete(n), focus() {} };
  ctx.document.querySelector = s => s === '.cv-minimap' ? map : null;
  ctx.cvMapUpdate = () => {};
  ctx.run("CV.view={x:200,y:100,z:1.5};CV.mapBounds={x:-100,y:50,w:1000,h:100};CV.pos.set('a',{x:400,y:500})");
  const pos = plain(ctx.run('[...CV.pos]')), area = ctx.cvViewport();
  const target = { closest: selector => selector === '.cv-minimap' ? map : null };
  events.fire('pointerdown', { target, button: 0, pointerId: 4, clientX: 140, clientY: 120 });
  const first = plain(ctx.run('CV.view'));
  assert.equal(first.z, 1.5); assert.equal((area.x + area.w / 2 - first.x) / first.z, 400); assert.equal((area.y + area.h / 2 - first.y) / first.z, 100);
  events.fire('pointermove', { pointerId: 4, clientX: 160, clientY: 120 });
  assert.equal(ctx.run('CV.view.x'), first.x - 150, '20 map pixels at .2 scale move the viewport 100 world units');
  assert.deepEqual(plain(ctx.run('CV.mapDrag.bounds')), { x: -100, y: 50, w: 1000, h: 100 });
  events.fire('pointerup'); assert.equal(ctx.run('CV.mapDrag'), null); assert.equal(ctx.run('CV.interacting'), false);
  events.fire('pointerdown', { target, button: 0, pointerId: 5, clientX: 140, clientY: 120 });
  events.fire('keydown', { key: 'Escape' });
  assert.equal(ctx.run('CV.mapDrag'), null); assert.equal(ctx.run('CV.interacting'), false); assert.equal(ctx.closed, undefined, 'Escape ends map dragging before closing the screen');
  const before = ctx.run('CV.view.x'); events.fire('keydown', { target, key: 'ArrowRight' });
  assert.equal(ctx.run('CV.view.x'), before - 96); assert.equal(ctx.run('CV.view.z'), 1.5); assert.equal(ctx.run('CV.follow'), true); assert.ok(ctx.run('CV.pauseUntil') > Date.now(), 'map navigation pauses following');
  assert.deepEqual(plain(ctx.run('[...CV.pos]')), pos);
});

test('screen clock updates the date after midnight without session events or page rendering', () => {
  const ctx = screen(), { intervals } = screenEvents(ctx), time = { textContent: '23:59' }, date = { textContent: 'old day' };
  let renders = 0; ctx.schedule = () => renders++;
  ctx.Date = class extends Date { toTimeString() { return '00:00'; } toLocaleDateString() { return 'new day'; } };
  ctx.document.querySelectorAll = s => s === '[data-scr-clk]' ? [time] : s === '[data-scr-date]' ? [date] : [];
  intervals.find(i => i.ms === 1000).fn();
  assert.equal(time.textContent, '00:00'); assert.equal(date.textContent, 'new day'); assert.equal(renders, 0);
});

test('camera actions after closing More measure the restored map height before their single camera move', () => {
  const ctx = screen(), events = screenEvents(ctx), measured = [];
  let menuVisible = false;
  const hud = { get offsetHeight() { return menuVisible ? 42 : 170; }, style: {}, toggleAttribute() {} };
  const menu = { remove: () => { menuVisible = false; } };
  ctx.document.querySelector = s => s === '.cv-hud' ? hud : s === '.cv-more' && menuVisible ? menu : null;
  ctx.cvMapUpdate = () => {};
  ctx.cvFitView = () => measured.push(ctx.cvViewport().h);
  ctx.cvFocusRoot = () => ctx.cvFitView();
  ctx.cvArrange = () => ctx.cvFitView();
  ctx.cvApply = () => measured.push(ctx.cvViewport().h);
  for (const action of ['overview', 'direction', 'arrange', 'root', 'fit', 'in', 'out', 'reset-zoom']) {
    ctx.run('CV.more=true;CV.view={x:50,y:60,z:1}'); menuVisible = true; measured.length = 0;
    events.fire('click', { target: { closest: selector => selector === '[data-cv]' ? { dataset: { cv: action, ownerId: 'a' } } : selector === '.cv-tools' && action !== 'root' ? {} : null } });
    assert.equal(menuVisible, false, action);
    assert.deepEqual(measured, [1200 - 16 - 198], `${action} reads the full map+toolbar height once, not the shorter open-menu HUD`);
  }
  for (const key of ['f', '0', '+', '-']) {
    ctx.run('CV.more=true;CV.view={x:50,y:60,z:1}'); menuVisible = true; measured.length = 0;
    events.fire('keydown', { key });
    assert.deepEqual(measured, [986], key);
  }
});

test('mini-map camera updates retain node DOM geometry until positions, sizes or selected root change', () => {
  const ctx = screen(), attributes = new Map(), frameAttrs = new Map(); let writes = 0;
  const group = { getAttribute: key => attributes.get(key), setAttribute: (key, value) => attributes.set(key, value), set innerHTML(value) { writes++; } };
  const svg = { setAttribute() {} }, frame = { setAttribute: (key, value) => frameAttrs.set(key, value) };
  const map = { querySelector: s => s === 'svg' ? svg : s === '.cv-map-nodes' ? group : frame };
  ctx.document.querySelector = s => s === '.cv-minimap' ? map : null;
  ctx.document.querySelectorAll = () => [{ querySelector: () => null, dataset: { cvid: 'a' }, offsetWidth: 380, offsetHeight: 200 }];
  ctx.run("CV.nodes.set('a',{id:'a'});CV.pos.set('a',{x:20,y:40});CV.focusSid='a';CV.view={x:50,y:60,z:1}");
  ctx.cvMapUpdate(); assert.equal(writes, 1); const x = frameAttrs.get('x');
  ctx.run('CV.view.x+=100'); ctx.cvMapUpdate(); assert.equal(writes, 1); assert.equal(frameAttrs.get('x'), x - 100);
  ctx.run("CV.focusSid='other'"); ctx.cvMapUpdate(); assert.equal(writes, 2);
  ctx.run("CV.pos.set('a',{x:60,y:40})"); ctx.cvMapUpdate(); assert.equal(writes, 3);
});

test('new cards fill three columns left to right, then start the next row without overlapping', () => {
  const ctx = screen();
  const rects = [];
  for (const h of [260, 180, 320, 200, 240, 150, 300]) {
    const p = ctx.cvPlace(rects, 380, h);
    rects.push({ ...p, w: 380, h });
  }
  assert.deepEqual(rects.slice(0, 3).map(r => [r.x, r.y]), [[0, 0], [404, 0], [808, 0]]);
  assert.ok(rects.every(r => r.x <= 808), 'never more than three columns');
  for (let i = 0; i < rects.length; i++) for (let j = i + 1; j < rects.length; j++) assert.equal(overlap(rects[i], rects[j]), false, `${i} overlaps ${j}`);
  assert.ok(rects[3].y > 0, 'fourth card starts a new row');
});

test('a card the user parked at the origin is not covered by the next one', () => {
  const ctx = screen();
  const p = ctx.cvPlace([{ x: 0, y: 0, w: 380, h: 300 }], 380, 200);
  assert.deepEqual(plain(p), { x: 404, y: 0 });
  const q = ctx.cvPlace([{ x: 0, y: 0, w: 380, h: 300 }, { x: 404, y: 0, w: 380, h: 300 }, { x: 808, y: 0, w: 380, h: 300 }], 380, 200);
  assert.deepEqual(plain(q), { x: 0, y: 324 });
});

test('fit centers the cards and never zooms in past the fit cap', () => {
  const ctx = screen();
  const v = ctx.cvFit([{ x: 0, y: 0, w: 380, h: 200 }], 1920, 1200, 56);
  assert.equal(v.z, 1.25, 'auto-fit stops at 125% so cards stay in proportion with the shell');
  assert.equal(v.x, (1920 - 380 * 1.25) / 2);
  assert.equal(Math.round(v.y), Math.round(56 + (1200 - 56 - 200 * 1.25) / 2));
  const wide = ctx.cvFit([{ x: -2000, y: 0, w: 380, h: 200 }, { x: 4000, y: 3000, w: 380, h: 200 }], 1920, 1200, 56);
  assert.ok(wide.z >= 0.25 && wide.z < 0.4);
  const empty = ctx.cvFit([], 1920, 1200, 56);
  assert.equal(empty.z, 1);
});

test('zooming keeps the world point under the cursor fixed and respects the limits', () => {
  const ctx = screen();
  const v = { x: 100, y: 50, z: 1 };
  const w = { x: (700 - v.x) / v.z, y: (400 - v.y) / v.z };
  const n = ctx.cvZoomAt(v, 700, 400, 1.5);
  assert.equal(n.z, 1.5);
  assert.ok(Math.abs(n.x + w.x * n.z - 700) < 1e-9 && Math.abs(n.y + w.y * n.z - 400) < 1e-9);
  assert.equal(ctx.cvZoomAt(v, 0, 0, 100).z, 2.5);
  assert.equal(ctx.cvZoomAt(v, 0, 0, 0.0001).z, 0.25);
});

test('waiting cards come first and completed tasks leave the canvas immediately', () => {
  const ctx = screen([
    { id: 'run', status: 'running', createdAt: 2, updatedAt: NOW - MIN, title: 'run' },
    { id: 'wait', status: 'waiting', createdAt: 1, waitSince: NOW - MIN, updatedAt: NOW, title: 'wait' },
    { id: 'old', status: 'done', createdAt: 0, endedAt: NOW - 40 * MIN, updatedAt: 0, title: 'old' },
    { id: 'fresh', status: 'done', createdAt: 3, endedAt: NOW - 5 * MIN, updatedAt: 0, title: 'fresh' },
    { id: 'gone', status: 'running', createdAt: 4, updatedAt: NOW, archived: true, title: 'gone' },
  ]);
  assert.deepEqual(plain(ctx.cvCards().map(s => s.id)), ['wait', 'run']);
});

test('shared canvas projects bounded derived state machines for large grouped sessions and current child branches', () => {
  const items = Array.from({ length: 219 }, (_, i) => ({ id: `i${i}`, group: `API / 模块${Math.floor(i / 20)}`, text: `API ${i}`, status: i < 101 ? 'done' : i === 101 ? 'doing' : 'todo' }));
  const owner = { id: 'p', title: 'API root', status: 'running', updatedAt: NOW, createdAt: 1, items };
  const children = Array.from({ length: 11 }, (_, i) => ({ id: `c${i}`, parentId: 'p', title: `child${i}`, status: 'blocked', updatedAt: NOW, createdAt: i + 2, items: [{ id: 'step', text: 'dependency work', status: 'blocked' }] }));
  children[7].status = 'running'; children[7].items[0].status = 'doing';
  const other = { id: 'q', title: 'other root', status: 'running', updatedAt: NOW, createdAt: 20, items: [] };
  const ctx = screen([owner, ...children, other]); ctx.run('CV.overview=false');
  assert.deepEqual(plain(ctx.cvCards().map(s => s.id)), ['q', 'c7', 'p']);
  assert.equal(ctx.run('CV.focusSid'), 'p');
  const nodes = ctx.cvFlowNodes();
  assert.ok(nodes.filter(n => n.nodeType === 'state' && n.ownerId === 'p').length <= 12, 'derived state machine stays bounded across 219 steps');
  ctx.renderScreen();
  assert.match(ctx.markup, /另有 10 个子任务/);
  assert.match(ctx.markup, /data-tip="画布上主任务清单的合计：101\/219"><b class="num">46%<\/b>总进度/);
  assert.match(ctx.markup, />10<\/b>等依赖/);
  assert.doesNotMatch(ctx.markup, /项等你/);
  const fresh = { id: 'new', title: 'new root', status: 'running', createdAt: 99, updatedAt: NOW, items: [] };
  ctx.S.sessions.set(fresh.id, fresh);
  ctx.visible = () => [...ctx.S.sessions.values()].filter(s => !s.archived);
  ctx.cvCards(); assert.equal(ctx.run('CV.focusSid'), 'p', 'new roots do not steal current selection');
  const before = plain(ctx.cvCards().map(s => s.id));
  ctx.run("CV.focusSid='q'");
  assert.deepEqual(plain(ctx.cvCards().map(s => s.id)), before, 'selecting another root only changes the camera target');
});

test('root navigation and overview preserve every projected ID and world coordinate while changing only the camera', () => {
  const tasks = ['a','b','c'].map((id,i)=>({id,status:'running',title:`${id} ${'long title '.repeat(20)}`,updatedAt:NOW,createdAt:i,items:[{id:'current',group:'API / 当前模块',text:'current API',status:'doing'}]}));
  const ctx=screen(tasks);ctx.renderScreen();
  const ids=plain([...ctx.run('CV.nodes.keys()')]);
  const elements=ids.map((id,i)=>({querySelector:()=>null,dataset:{cvid:id},offsetWidth:320,offsetHeight:120,style:{},id}));
  ctx.document.querySelectorAll=()=>elements;
  const stage={getBoundingClientRect:()=>({left:240,top:66,width:1672,height:1126})},detail={offsetWidth:420};
  ctx.document.querySelector=s=>s==='.cv-stage'?stage:s==='.cv-detail'?detail:null;
  ctx.cvApply=()=>{};ctx.run(`CV.pos=new Map(${JSON.stringify(ids.map((id,i)=>[id,{x:(i%3)*420,y:Math.floor(i/3)*600}]))})`);
  const coordinates=plain(ctx.run('[...CV.pos]'));
  ctx.run("CV.pendingReveal.add('a');CV.needsFocus=true;CV.needsArrange=true");
  const beforeView=plain(ctx.run('CV.view'));
  ctx.cvFocusRoot('b',false);ctx.renderScreen();
  assert.equal(ctx.run('CV.pendingReveal.size'),0);assert.equal(ctx.run('CV.needsArrange'),false);
  assert.equal(ctx.run('CV.needsFocus'),false,'root selection does not turn into a topology-driven rearrange');
  assert.deepEqual(plain([...ctx.run('CV.nodes.keys()')]),ids);
  assert.deepEqual(plain(ctx.run('[...CV.pos]')),coordinates);
  assert.notDeepEqual(plain(ctx.run('CV.view')),beforeView);
  assert.ok(ctx.run('CV.view.z')>=1,'current work stays readable with a details pane');
  ctx.run('CV.overview=true');ctx.cvFitView(false);ctx.renderScreen();
  assert.deepEqual(plain([...ctx.run('CV.nodes.keys()')]),ids,'overview changes camera input, not the projection');
  assert.deepEqual(plain(ctx.run('[...CV.pos]')),coordinates);
  ctx.cvFocusRoot('a',false);ctx.renderScreen();
  assert.deepEqual(plain([...ctx.run('CV.nodes.keys()')]),ids);
  assert.deepEqual(plain(ctx.run('[...CV.pos]')),coordinates);
  assert.doesNotMatch(ctx.markup,/scr-side|cv-rail|cv-root-switch/);
  assert.match(ctx.markup,/cv-task-pill[^>]*data-tip="a long title/,'long root labels keep a complete hover title');
  assert.deepEqual(plain(ctx.cvViewport()),{x:256,y:82,w:1672-16-448,h:1126-32});
});

test('with following switched off, non-selected root state or module updates do not schedule camera focus or change selection', () => {
  const tasks=['a','b'].map((id,i)=>({id,status:'running',createdAt:i,updatedAt:NOW,title:id,items:[]}));
  const ctx=screen(tasks);ctx.run('CV.follow=false');ctx.renderScreen();ctx.run("CV.focusSid='a';CV.focusTopology=null");ctx.renderScreen();
  ctx.run('CV.needsFocus=false;CV.needsArrange=false;CV.pendingReveal.clear()');
  tasks[1].status='waiting';tasks[1].statusNote='new background question';ctx.renderScreen();
  assert.equal(ctx.run('CV.focusSid'),'a');assert.equal(ctx.run('CV.needsFocus'),false);assert.equal(ctx.run('CV.needsArrange'),false);
  tasks[1].items=[{id:'new',group:'后台 / 新模块',text:'background API',status:'doing'}];ctx.renderScreen();
  assert.equal(ctx.run('CV.needsFocus'),false);
});

test('auto-follow jumps to a new waiting notice first, follows updates in the selected root at once, and waits out the dwell before switching roots', () => {
  const tasks=['a','b','c'].map((id,i)=>({id,status:'running',createdAt:i,updatedAt:NOW+i,title:id,items:[{id:'x',text:`${id} step`,status:'todo'}]}));
  const ctx=screen(tasks);let clock=50000;ctx.Date=class extends Date{static now(){return clock;}};
  ctx.run("CV.followScope='global';CV.focusSid='a'");ctx.renderScreen();
  assert.equal(ctx.run('CV.focusSid'),'a','the first render records signatures without treating existing work as an update');
  tasks[1].status='waiting';tasks[1].waitSince=NOW;ctx.renderScreen();
  assert.equal(ctx.run('CV.focusSid'),'b','a new waiting notice wins');assert.equal(ctx.run('CV.needsFocus'),true);
  assert.equal(ctx.run('CV.followAt'),50000);
  // Use real geometry to initiate the requested camera; scheduling alone is not a viewed wait.
  ctx.document.querySelectorAll = selector => selector === '.cv-world>.cv-card' ? tasks.map(s => ({querySelector:()=>null,dataset:{cvid:s.id},offsetWidth:380,offsetHeight:180})) : [];
  ctx.run("CV.pos=new Map([['a',{x:0,y:0}],['b',{x:450,y:0}],['c',{x:900,y:0}]])");
  ctx.cvFitView(false);

  ctx.run('CV.needsFocus=false');tasks[1].statusNote='reworded question';ctx.renderScreen();
  assert.equal(ctx.run('CV.needsFocus'),false,'rewording an already seen question does not move the camera');
  clock+=1000;tasks[2].items[0].status='doing';ctx.renderScreen();
  assert.equal(ctx.run('CV.focusSid'),'b','another root waits until the current target has been shown for 8 seconds');
  assert.equal(ctx.run('CV.followQueued'),'c');
  clock+=8000;ctx.cvFollowGo([ctx.run('CV.followQueued')]);clock+=240;ctx.cvRevealPending();
  assert.equal(ctx.run('CV.focusSid'),'c');assert.equal(ctx.run('CV.followQueued'),'');
  ctx.run('CV.needsFocus=false');tasks[2].items[0].status='done';ctx.renderScreen();
  assert.equal(ctx.run('CV.focusSid'),'c');assert.equal(ctx.run('CV.needsFocus'),false,'finishing the current step holds the camera during the handoff gap');
  ctx.run('CV.needsFocus=false');ctx.cvPauseFollow();tasks[0].items[0].status='doing';ctx.renderScreen();
  assert.equal(ctx.run('CV.focusSid'),'c','a manual pause keeps the camera where the user put it');assert.equal(ctx.run('CV.lastActive'),'a');
  clock+=15100;ctx.cvResumeFollow();ctx.cvRevealPending();
  assert.equal(ctx.run('CV.focusSid'),'a','resuming after the idle period goes to the latest activity');assert.equal(ctx.run('CV.pauseUntil'),0);
  assert.equal(plain(ctx.cvFollowState()).state,'on');
  ctx.run('CV.follow=false');assert.equal(plain(ctx.cvFollowState()).state,'off');
});

test('waiting backlog is consumed only by a real camera move and respects dwell across repeated renders', () => {
  const tasks = [
    {id:'older',title:'older question',status:'waiting',waitSince:100,updatedAt:NOW,items:[]},
    {id:'newer',title:'newer question',status:'waiting',waitSince:200,updatedAt:NOW,items:[]},
    {id:'live',title:'working',status:'running',updatedAt:NOW,items:[{id:'i',text:'step',status:'todo'}]},
  ];
  const ctx=screen(tasks);let clock=50000;ctx.Date=class extends Date{static now(){return clock;}};
  ctx.run("CV.followScope='global'");ctx.renderScreen();ctx.renderScreen();ctx.renderScreen();
  assert.equal(ctx.run('CV.focusSid'),'newer');
  assert.equal(ctx.run('CV.seenWaits.size'),0,'three renders do not pretend a pending camera reached a question');
  ctx.cvFitView(false);assert.equal(ctx.run('CV.seenWaits.size'),0,'missing DOM geometry cannot consume the question');
  ctx.document.querySelectorAll=selector=>selector==='.cv-world>.cv-card'?tasks.map(s=>({querySelector:()=>null,dataset:{cvid:s.id},offsetWidth:380,offsetHeight:180})):[];
  ctx.run("CV.pos=new Map([['older',{x:0,y:0}],['newer',{x:450,y:0}],['live',{x:900,y:0}]])");
  ctx.cvFitView(false);
  assert.equal(ctx.run("CV.seenWaits.has('newer:200')"),true);assert.equal(ctx.run('CV.pendingWait'),null);
  ctx.renderScreen();clock+=7999;ctx.renderScreen();
  assert.equal(ctx.run('CV.focusSid'),'newer');assert.equal(ctx.run('CV.followQueued'),'older');
  clock+=2;ctx.cvFollowGo([ctx.run('CV.followQueued')]);
  assert.equal(ctx.run('CV.focusSid'),'older');assert.equal(ctx.run("CV.seenWaits.has('older:100')"),false);
  // A genuinely newer question can preempt the old backlog before its camera executes.
  tasks[2].status='waiting';tasks[2].waitSince=300;ctx.renderScreen();
  assert.equal(ctx.run('CV.focusSid'),'live');assert.equal(ctx.run("CV.seenWaits.has('older:100')"),false);
  ctx.cvFitView(false);assert.equal(ctx.run("CV.seenWaits.has('live:300')"),true);
  clock+=8001;ctx.renderScreen();assert.equal(ctx.run('CV.pendingWait.id'),'older');
  tasks[0].status='done';tasks[0].endedAt=NOW;ctx.renderScreen();
  assert.equal(ctx.run('CV.pendingWait'),null,'resolved pending questions cannot block normal follow');
});

function handoffCamera(summaryGroup = '') {
  const tasks = [
    {id:'p',title:'parent',status:'running',updatedAt:NOW,items:[{id:'summary',status:'doing',group:summaryGroup}]},
    {id:'b',parentId:'p',title:'B',status:'running',updatedAt:NOW,items:[{id:'b1',status:'todo'}]},
    {id:'c',parentId:'p',title:'C',status:'running',updatedAt:NOW,items:[{id:'c1',status:'doing'}]},
  ];
  const ctx=screen(tasks),timers=new Map(),moves=[];let clock=10000,sequence=0;
  ctx.Date=class extends Date{static now(){return clock;}};
  ctx.setTimeout=(fn,ms)=>{const id=++sequence;timers.set(id,{fn,at:clock+ms});return id;};ctx.clearTimeout=id=>timers.delete(id);
  ctx.cvSave=()=>{};ctx.cvApply=()=>moves.push(ctx.run('CV.focusOwner || CV.focusSid'));
  ctx.run("CV.focusSid='p';CV.pos=new Map([['p',{x:0,y:0}],['b',{x:500,y:0}],['c',{x:1000,y:0}]])");
  ctx.renderScreen();
  ctx.document.querySelectorAll=selector=>selector==='.cv-world>.cv-card'?[...ctx.run('CV.nodes.keys()')].map(id=>({querySelector:()=>null,dataset:{cvid:id},offsetWidth:380,offsetHeight:180})):[];
  ctx.run("CV.focusOwner='c'");ctx.cvFitView(false);moves.length=0;
  return {ctx,tasks,moves,timers,time:value=>{clock=value;},advance:until=>{
    let turns=0;
    while([...timers.values()].some(t=>t.at<=until)) {
      assert.ok(turns++<50,'timers settle within the bounded test clock');
      const [id,t]=[...timers].sort((a,b)=>a[1].at-b[1].at)[0];timers.delete(id);clock=t.at;t.fn();
    }
    clock=until;
  }};
}

test('C-to-B execution handoff holds the gap and travels directly to the active state without a parent stop', () => {
  for (const group of ['', '调度 / 汇总']) {
  const {ctx,tasks,moves,time,advance}=handoffCamera(group);
  const before=plain(ctx.run('CV.view'));
  time(10100);tasks[2].items[0].status='done';ctx.renderScreen();advance(10500);
  assert.deepEqual(moves,[]);assert.deepEqual(plain(ctx.run('CV.view')),before,'C done / B todo keeps the visible camera');
  time(10600);tasks[1].items[0].status='doing';ctx.renderScreen();
  advance(11199);assert.deepEqual(moves,[],'a real same-root switch observes the short dwell');
  advance(11200);assert.deepEqual(moves,['b:sm:st1']);assert.equal(ctx.run('CV.focusOwner'),'b:sm:st1');
  time(11300);tasks[0].items[0].status='done';ctx.renderScreen();advance(11600);
  assert.deepEqual(moves,['b:sm:st1'],'parent rollup cannot steal the executing leaf');
  time(11700);tasks[2].items[0].status='doing';ctx.renderScreen();
  time(11800);tasks[2].items[0].status='done';ctx.renderScreen();advance(13000);
  assert.deepEqual(moves,['b:sm:st1'],'a queued leaf that ended before the timer is not visited');
  assert.match(ctx.run("CV.sigs.get('c')"), /done/, 'off-canvas source updates remain in the signature history');
  time(13100);tasks[2].items[0].status='doing';ctx.renderScreen();
  assert.equal(ctx.run('CV.autoSince'),13100,'returning doing child is observed without another external report');
  for(let t=13200;t<=13800;t+=100){time(t);ctx.cvFollowGo(['c']);}
  assert.ok(ctx.run('CV.autoDue')<=13900,'continuous updates have an 800ms merge bound');
  advance(13900);assert.deepEqual(moves,['b:sm:st1','c:sm:st1'],'the actual camera moves within the 800ms bound despite updates every 100ms');
  }
});

test('default current scope contains waiting and update follow, while the scope menu changes no camera', () => {
  const tasks=[
    {id:'p',title:'current project',status:'running',updatedAt:NOW,items:[{id:'i',status:'doing'}]},
    {id:'kid',parentId:'p',title:'delegate',status:'running',updatedAt:NOW,items:[{id:'k',status:'doing'}]},
    {id:'other',title:'other project',status:'running',updatedAt:NOW,items:[{id:'x',status:'todo'}]},
  ];
  const ctx=screen(tasks),events=screenEvents(ctx);ctx.run("CV.focusSid='p';CV.view={x:90,y:120,z:1}");ctx.renderScreen();
  assert.equal(ctx.run('CV.followScope'),'current');
  tasks[2].status='waiting';tasks[2].waitSince=300;ctx.renderScreen();
  assert.equal(ctx.run('CV.focusSid'),'p');assert.equal(ctx.run('CV.pendingWait'),null);
  tasks[1].status='waiting';tasks[1].waitSince=100;ctx.renderScreen();
  assert.equal(ctx.run('CV.pendingWait.id'),'kid','the newer foreign wait does not mask the current project question');
  const before=plain(ctx.run('CV.view'));
  ctx.run("CV.followQueued='other';CV.more=true");ctx.renderScreen();
  assert.match(ctx.markup,/data-scope="current" aria-pressed="true"/);
  events.fire('click',{target:{closest:selector=>selector==='[data-cv]'?{dataset:{cv:'follow-scope',scope:'global'}}:selector==='.cv-tools'?{}:null}});
  ctx.renderScreen();
  assert.equal(ctx.run('CV.followScope'),'global');assert.equal(ctx.run('CV.followQueued'),'');assert.equal(ctx.run('CV.pendingWait'),null);
  assert.deepEqual(plain(ctx.run('CV.view')),before,'changing scope alone never moves the camera');
  let saved;ctx.store.set=(_,value)=>{saved=value;};ctx.setTimeout=fn=>{fn();return 0;};ctx.cvSave();
  assert.equal(saved.followScope,'global');ctx.store.get=()=>saved;ctx.cvLoad();assert.equal(ctx.run('CV.followScope'),'global');
  ctx.store.get=()=>({followScope:'unknown'});ctx.cvLoad();assert.equal(ctx.run('CV.followScope'),'current');
});

test('rendered world retains the runtime camera duration during in-flight SSE morphs', () => {
  const ctx=screen([{id:'p',title:'task',status:'running',updatedAt:NOW,items:[{id:'i',status:'doing'}]}]);
  ctx.run("CV.anim=true;CV.camMs=640;CV.view={x:45,y:50,z:1}");ctx.renderScreen();
  assert.match(ctx.markup,/class="cv-world[^"]* anim"[^>]*style="[^"]*transition-duration:640ms/);
  ctx.S.sessions.get('p').title='updated';ctx.renderScreen();
  assert.match(ctx.markup,/transition-duration:640ms/,'a title-only SSE cannot reset animation duration to the CSS default');
});

function layoutWorld(ctx, heights, positions, selected='a', migrating=false) {
  const els=Object.entries(heights).map(([id,h])=>({querySelector:()=>null,dataset:{cvid:id},offsetWidth:380,offsetHeight:h,style:{}}));
  const world={querySelectorAll:()=>els};
  ctx.document.querySelector=s=>s==='.cv-world'?world:null;
  ctx.document.querySelectorAll=()=>els;
  ctx.cvWatch=ctx.cvEdges=()=>{};
  let fits=0;ctx.cvFitView=()=>{fits++;};
  ctx.setupPositions=positions;ctx.setupHeights=heights;ctx.selected=selected;ctx.migrating=migrating;
  ctx.run("CV.nodes=new Map([...S.sessions]);CV.pos=new Map(Object.entries(setupPositions));CV.sizes=new Map(Object.keys(setupHeights).map(id=>[id,{w:380,h:120}]));CV.focusSid=selected;CV.migrateLayout=migrating;CV.follow=false;CV.view={x:99,y:77,z:1.1}");
  return {els,fits:()=>fits};
}

test('returning saved module positions avoid real agent cards without rearranging clean positions', () => {
  for (const direction of ['horizontal', 'vertical']) for (const collide of [true, false]) {
    const tasks = [
      { id: 'p', status: 'running', updatedAt: NOW, items: [] },
      { id: 'agent', parentId: 'p', status: 'running', updatedAt: NOW, items: [] },
      { id: 'module', ownerId: 'p', parentId: 'p', status: 'running', items: [] },
    ];
    const ctx = screen(tasks), positions = { p: { x: 0, y: 0 }, agent: { x: 0, y: 300 }, module: { x: collide ? 100 : 600, y: 300 } };
    const { els, fits } = layoutWorld(ctx, { p: 120, agent: 140, module: 170 }, positions, 'p');
    els.find(el => el.dataset.cvid === 'module').offsetWidth = 220;
    ctx.directionFixture = direction;
    ctx.run("CV.direction=directionFixture;CV.sizes=new Map([['p',{w:380,h:120}],['agent',{w:380,h:140}]])");
    ctx.cvLayout();
    const rects = els.map(el => ({ ...ctx.run(`CV.pos.get('${el.dataset.cvid}')`), w: el.offsetWidth, h: el.offsetHeight }));
    for (let i = 0; i < rects.length; i++) for (let j = i + 1; j < rects.length; j++) assert.equal(overlap(rects[i], rects[j]), false, `${direction}, collide=${collide}`);
    assert.deepEqual(plain(ctx.run("CV.pos.get('p')")), positions.p);
    if (!collide) assert.deepEqual(plain(ctx.run('Object.fromEntries(CV.pos)')), positions, 'restored hand positions remain if already clear');
    const settled = plain(ctx.run('[...CV.pos]'));
    ctx.cvLayout();
    assert.deepEqual(plain(ctx.run('[...CV.pos]')), settled, 'stable SSE layout does not move the repaired tree again');
    assert.equal(fits(), 0);
  }
});

test('resize observations merge actual size changes and use arrange targets instead of animation offsets', () => {
  const ctx = screen(['a', 'b'].map(id => ({ id, status: 'running', updatedAt: NOW, items: [] })));
  const watch = ctx.cvWatch, positions = { a: { x: 0, y: 0 }, b: { x: 0, y: 168 } };
  const { els } = layoutWorld(ctx, { a: 120, b: 120 }, positions, 'a');
  ctx.cvWatch = watch;
  const frames = [], observed = [];
  let callback, layouts = 0, maps = 0;
  ctx.ResizeObserver = class { constructor(fn) { callback = fn; } observe(el) { observed.push(el); } };
  ctx.requestAnimationFrame = fn => { frames.push(fn); return frames.length; };
  ctx.cvMapUpdate = () => { maps++; };
  const layout = ctx.cvLayout;
  ctx.cvLayout = () => { layouts++; layout(); };
  ctx.cvWatch(ctx.document.querySelector('.cv-world'));
  const entries = els.map(target => ({ target }));
  callback(entries);
  assert.equal(frames.length, 0, 'the initial observer delivery matches measured sizes and does not relayout');
  ctx.run('CV.arranging=1');
  // In-flight DOM positions overlap even though target positions are distinct.
  for (const el of els) { el.offsetLeft = 0; el.offsetTop = 0; }
  els[0].offsetHeight = 130;
  callback(entries); callback(entries); ctx.cvEdgesSoon();
  assert.equal(frames.length, 1, 'resize and drag-edge refresh share one frame');
  frames.shift()();
  assert.equal(layouts, 1); assert.equal(maps, 1);
  assert.deepEqual(plain(ctx.run('Object.fromEntries(CV.pos)')), positions, 'animation intermediates cannot trigger false collisions');
  els[0].offsetHeight = 204;
  callback(entries); callback(entries); frames.shift()();
  assert.equal(layouts, 2);
  const settled = plain(ctx.run('Object.fromEntries(CV.pos)'));
  assert.equal(overlap({ ...settled.a, w: 380, h: 204 }, { ...settled.b, w: 380, h: 120 }), false, 'real asynchronous growth is resolved without another SSE');
  callback(entries);
  assert.equal(frames.length, 0, 'the post-layout observer delivery cannot loop');
  ctx.cvLayout();
  assert.deepEqual(plain(ctx.run('Object.fromEntries(CV.pos)')), settled);
  assert.equal(observed.length, 2, 'existing cards are observed once');
});

test('edge flow is an independent remembered menu preference and stops only the dynamic paths', () => {
  const task = { id: 'a', status: 'running', updatedAt: NOW, items: [{ id: 'i', status: 'doing' }] };
  const ctx = screen([task]), events = screenEvents(ctx);
  assert.equal(ctx.run('CV.edgeFlow'), true);
  const classes = new Set(), svg = { children: [], classList: { toggle: (name, on) => on ? classes.add(name) : classes.delete(name) } };
  const world = { querySelector: () => svg, querySelectorAll: () => [] };
  ctx.document.querySelector = s => s === '.cv-world' ? world : null;
  ctx.run('CV.more=true');
  assert.match(ctx.cvHudHtml(), /data-cv="edge-flow" role="switch" aria-checked="true"/);
  events.fire('click', { target: { closest: s => s === '[data-cv]' ? { dataset: { cv: 'edge-flow' } } : s === '.cv-tools' ? {} : null } });
  assert.equal(ctx.run('CV.edgeFlow'), false);
  assert.equal(classes.has('flow-off'), true);
  assert.equal(ctx.flowing(task), true, 'the preference does not change execution state used elsewhere');
  assert.match(ctx.cvHudHtml(), /data-cv="edge-flow" role="switch" aria-checked="false"/);
  let saved; ctx.store.set = (_, value) => { saved = value; }; ctx.setTimeout = fn => { fn(); return 0; }; ctx.cvSave();
  assert.equal(saved.edgeFlow, false);
  ctx.store.get = () => saved; ctx.cvLoad(); assert.equal(ctx.run('CV.edgeFlow'), false);
  ctx.store.get = () => ({}); ctx.cvLoad(); assert.equal(ctx.run('CV.edgeFlow'), true);
  ctx.document.hidden = true; ctx.cvEdges();
  assert.equal(classes.has('paused'), true);
  assert.equal(classes.has('flow-off'), false);
  assert.match(html, /\.cv-edges\.flow-off \.cv-flow\{display:none;animation:none\}/);
  assert.match(html, /\.cv-edges \.cv-flow\{[^}]*stroke-dasharray:3 97[^}]*animation:cv-flow 4\.8s/);
  assert.match(html, /@media \(prefers-reduced-motion:reduce\)[^\n]*\.cv-edges \.cv-flow\{display:none;animation:none\}/);
  assert.match(html, /\[data-idle\] \*,\[data-idle\] \*::after,\[data-idle\] \*::before\{animation-play-state:paused!important\}/);
});

test('same-ID height growth locally avoids collisions and preserves selected-root position and manual camera', () => {
  const tasks=['a','b','c'].map(id=>({id,title:id,status:'running',updatedAt:NOW,items:[]}));
  const ctx=screen(tasks);const initial={a:{x:0,y:0},b:{x:0,y:168},c:{x:0,y:1000}};
  const {fits}=layoutWorld(ctx,{a:204,b:120,c:120},initial,'b');ctx.cvLayout();
  assert.deepEqual(plain(ctx.run("CV.pos.get('b')")),initial.b,'background growth moves the background tree, not the selected root');
  assert.deepEqual(plain(ctx.run("CV.pos.get('c')")),initial.c,'an unrelated root is not globally rearranged');
  assert.notDeepEqual(plain(ctx.run("CV.pos.get('a')")),initial.a);
  assert.deepEqual(plain(ctx.run('CV.view')),{x:99,y:77,z:1.1});assert.equal(fits(),0);
  const rects=plain(ctx.run('[...CV.pos].map(([id,p])=>({...p,w:380,h:setupHeights[id]}))'));
  for(let i=0;i<rects.length;i++)for(let j=i+1;j<rects.length;j++)assert.equal(overlap(rects[i],rects[j]),false);
});

test('v2 layout migration preserves clean hand positions and resolves only actual old overlaps', () => {
  const tasks=['a','b'].map(id=>({id,title:id,status:'running',updatedAt:NOW,items:[]}));
  for(const collide of [false,true]){
    const ctx=screen(tasks),positions={a:{x:123,y:456},b:{x:collide?123:900,y:456}};
    const {fits}=layoutWorld(ctx,{a:120,b:120},positions,'a',true);ctx.cvLayout();
    assert.deepEqual(plain(ctx.run("CV.pos.get('a')")),positions.a);
    if(collide)assert.notDeepEqual(plain(ctx.run("CV.pos.get('b')")),positions.b);
    else assert.deepEqual(plain(ctx.run('[...CV.pos]')),Object.entries(positions));
    assert.equal(ctx.run('CV.migrateLayout'),false);
    assert.equal(fits(),0,'a v2 manual camera is not refocused during position migration');
    assert.deepEqual(plain(ctx.run('CV.view')),{x:99,y:77,z:1.1});
    const settled=plain(ctx.run('[...CV.pos]'));ctx.cvLayout();assert.deepEqual(plain(ctx.run('[...CV.pos]')),settled,'migration does not repeat');
  }
});

test('current fit shortcuts share camera-only semantics and keyboard navigation is immediate', () => {
  const ctx=screen([{id:'a',status:'running',updatedAt:NOW,items:[]}]);ctx.renderScreen();
  let animation;ctx.cvFitView=anim=>{animation=anim;};
  ctx.run("CV.overview=true;CV.pendingReveal.add('a');CV.needsFocus=true");ctx.cvFitCurrent(false);
  assert.equal(animation,false);assert.equal(ctx.run('CV.overview'),false);assert.equal(ctx.run('CV.pendingReveal.size'),0);
  assert.match(html,/cvFocusRoot\(b.dataset.ownerId, e.detail !== 0\)/);
  assert.match(html,/e.key === '0'[\s\S]*?cvFitCurrent\(false\)/);
  assert.match(html,/'dblclick'[\s\S]*?cvFitCurrent\(true\)/);
});

test('readable vertical fallback places the current leaf near the bottom so ancestors remain above it', () => {
  const task={id:'p',status:'running',title:'root',updatedAt:NOW,items:[{id:'i0',group:'Init',text:'init',status:'done'},{id:'api',group:'API',text:'current API',status:'doing'}]};
  const ctx=screen([task]);ctx.innerWidth=1280;ctx.innerHeight=800;ctx.renderScreen();
  const nodes=plain([...ctx.run('CV.nodes.values()')]);
  const els=nodes.map((n,i)=>({querySelector:()=>null,dataset:{cvid:n.id},offsetWidth:n.ownerId?320:380,offsetHeight:i===0?320:120}));
  ctx.document.querySelectorAll=()=>els;ctx.document.querySelector=s=>s==='.scr-h'?{offsetHeight:70}:s==='.cv-rail'?{offsetWidth:96}:null;
  ctx.cvApply=()=>{};
  ctx.nodesFixture=nodes;ctx.run("CV.direction='vertical';CV.focusSid='p';CV.pos=new Map(nodesFixture.map((n,i)=>[n.id,{x:0,y:i*400}]))");
  const before=plain(ctx.run('[...CV.pos]'));ctx.cvFitView(false);
  const leaf=nodes.find(n=>n.nodeType==='state'&&n.isCurrent),p=ctx.run(`CV.pos.get(${JSON.stringify(leaf.id)})`),view=ctx.run('CV.view'),area=ctx.cvViewport();
  assert.equal(view.z,1);assert.equal(p.y+view.y+120,area.y+area.h-24);
  assert.ok(p.y+view.y>area.y+24,'the current leaf no longer sits at the top above an empty lower viewport');
  assert.deepEqual(plain(ctx.run('[...CV.pos]')),before,'viewport refinement never moves nodes');
});

test('follow off suppresses topology camera movement and direction/follow settings round-trip without discarding hand positions', () => {
  const { ctx, fire } = cameraScreen();
  const before = plain(ctx.run('[...CV.pos]')), view = plain(ctx.run('CV.view'));
  ctx.run('CV.follow=false;CV.needsArrange=true');
  let arranged=0;ctx.cvArrange=()=>{arranged++;};
  ctx.cvNewContent(new Set(['b']),false); fire();
  assert.equal(arranged,0);assert.deepEqual(plain(ctx.run('CV.view')),view);
  assert.deepEqual(plain(ctx.run('[...CV.pos]')),before);
  const saved={layoutVersion:3,direction:'vertical',follow:false,focusSid:'a',topology:'same',pos:{a:{x:444,y:333}},view:{x:3,y:7,z:1.25}};
  ctx.store.get=()=>saved;ctx.cvLoad();
  assert.equal(ctx.run('CV.direction'),'vertical');assert.equal(ctx.run('CV.follow'),false);
  assert.equal(ctx.run('CV.focusSid'),'a');assert.deepEqual(plain(ctx.run("CV.pos.get('a')")),{x:444,y:333});
});

test('vertical layout shares top origin and places descendants downward without overlap', () => {
  const ctx = screen();
  const nodes = [{ id:'p',w:380,h:140 },{ id:'a',parentId:'p',w:320,h:180 },{ id:'g',parentId:'a',w:320,h:230 },{ id:'b',parentId:'p',w:320,h:120 },{ id:'q',w:380,h:240 }];
  const vertical = ctx.cvArrangeLayout(nodes, 1280, 'vertical');
  assert.equal(vertical.get('p').y, 0); assert.equal(vertical.get('q').y, 0);
  assert.ok(vertical.get('a').y >= 140 + 72);
  assert.ok(vertical.get('g').y >= vertical.get('a').y + 180 + 72);
  const rects = nodes.map(n => ({...n,...vertical.get(n.id)}));
  for(let i=0;i<rects.length;i++)for(let j=i+1;j<rects.length;j++)assert.equal(overlap(rects[i],rects[j]),false);
  ctx.run("CV.direction='vertical'");
  const curve=ctx.cvEdgePath({x:0,y:0,w:380,h:140},{x:900,y:212,w:320,h:180});
  assert.match(curve,/^M190 140 C190 /,'vertical branches leave the parent bottom even when the child is far right');
  assert.match(curve,/1060 212$/,'vertical branches reach the child top center');
});

test('result summaries count unique item IDs and keep completed execution separate from validation', () => {
  const ctx = screen();
  const items = [{id:'a',status:'done'},{id:'b',status:'done',result:'failed',note:'actual failure',evidence:'reply <unsafe>'},{id:'c',status:'done',result:'unknown'},{id:'d',status:'skipped',result:'unverified'},{id:'e',status:'done',result:'passed'}];
  assert.equal(ctx.cvResultSummary([...items,items[1]]), '执行 5/5 · 通过 1 · 失败 1 · 未知 1 · 未验证 1 · 已排除 1');
  const owner = {id:'r',title:'API suite',status:'paused',updatedAt:NOW,items};
  ctx.S.sessions.set('r',owner);ctx.STATUS={paused:'待续'};
  ctx.cvOpenDetails('r');
  let markup=ctx.cvDetailHtml();
  assert.match(markup,/class="cv-result failed"/);assert.match(markup,/reply &lt;unsafe>/);
  assert.match(markup,/未填写结果的步骤不计为通过/);
  ctx.run("CV.detailFilter='result'");markup=ctx.cvDetailHtml();
  assert.doesNotMatch(markup,/data-item-id="a"/);assert.match(markup,/data-item-id="b"/);
  assert.equal(ctx.run('cvFollowing()'),false,'reading details pauses camera following');assert.equal(ctx.run('CV.follow'),true,'the user switch stays on');
  items[4].status='skipped';
  assert.match(ctx.cvResultSummary(items), /通过 0/,'a skipped step is never counted as passed');
  items[1].resultHistory=[{at:NOW-MIN,result:'unknown',note:'before retry',evidence:'receipt A'},{at:NOW,result:'failed',note:'recheck',evidence:'receipt B'}];
  markup=ctx.cvDetailHtml();
  assert.match(markup,/结果记录 2/);assert.match(markup,/receipt A/);assert.match(markup,/receipt B/);
});

test('validation totals include unreported items and exclude skipped items from every result category', () => {
  const ctx = screen();
  const cases = [
    {id:'old-done',status:'done'}, {id:'future',status:'todo'},
    ...['passed','failed','unknown','unverified'].map(result => ({id:result,status:'done',result})),
    ...['passed','failed','unknown','unverified'].map(result => ({id:'excluded-'+result,status:'skipped',result})),
  ];
  assert.equal(ctx.cvResultSummary([...cases,cases[0]]), '执行 9/10 · 通过 1 · 失败 1 · 未知 1 · 未验证 3 · 已排除 4');
});

test('active sub-agents keep only a compact finished parent context', () => {
  const ctx = screen([
    { id: 'p1', status: 'running', createdAt: 1, updatedAt: NOW, title: 'live parent' },
    { id: 'k1', parentId: 'p1', status: 'running', createdAt: 2, updatedAt: NOW, title: 'kid of live parent' },
    { id: 'p2', status: 'done', createdAt: 1, endedAt: NOW - 50 * MIN, updatedAt: 0, title: 'old parent' },
    { id: 'k2', parentId: 'p2', status: 'running', createdAt: 3, updatedAt: NOW, title: 'kid of old parent' },
    { id: 'k3', parentId: 'p2', status: 'waiting', createdAt: 4, waitSince: NOW, updatedAt: NOW, title: 'waiting kid' },
  ]);
  assert.deepEqual(plain(ctx.cvCards().map(s => s.id)), ['k3', 'k2', 'k1', 'p1', 'p2']);
  const context = ctx.cvCards().find(s => s.id === 'p2');
  assert.equal(context.canvasContext, true);
  assert.doesNotMatch(ctx.cvCard(context, () => false), /data-sid=|cv-scope|s-items/);
});

test('state machine nodes project all stages from explicit schema and derive linear stages when omitted', () => {
  const owner = { id: 'p', agent: 'codex', status: 'running', updatedAt: NOW, items: [
    { id: 'i1', stateId: 'auth', text: 'verify', status: 'doing' },
    { id: 'i2', stateId: 'store', text: 'persist', status: 'todo' },
  ], stateMachine: {
    initial: 'auth', current: 'auth', source: 'explicit',
    states: [{ id: 'auth', label: '鉴权', kind: 'initial' }, { id: 'store', label: '存储', kind: 'active' }, { id: 'done', label: '完成', kind: 'terminal' }],
    transitions: [{ from: 'auth', to: 'store', event: 'ok' }, { from: 'store', to: 'done', event: 'finish' }],
  } };
  const ctx = screen([owner]);
  const states = ctx.cvFlowNodes().filter(n => n.nodeType === 'state');
  assert.deepEqual(plain(states.map(n => n.stateId)), ['auth', 'store', 'done']);
  assert.equal(states[0].ownerId, owner.id);
  assert.equal(states[0].isCurrent, true);
  assert.equal(ctx.flowing(states[0]), true);
  assert.equal(ctx.flowing(states[1]), false);
});

test('state machine edges stop flowing when owner is waiting, blocked, dormant or planning', () => {
  const owner = { id: 'p', status: 'running', updatedAt: NOW, endedAt: NOW, items: [
    { id: 'a', text: 'step 1', status: 'done' },
    { id: 'b', text: 'step 2', status: 'doing' },
  ] };
  const ctx = screen([owner]);
  const cur = () => ctx.cvFlowNodes().find(n => n.nodeType === 'state' && n.isCurrent);
  assert.equal(ctx.flowing(cur()), true);
  for (const status of ['waiting', 'blocked', 'planning', 'paused']) {
    owner.status = status;
    assert.equal(ctx.flowing(cur()), false, `${status} owner stops flow beam`);
  }
  owner.status = 'done';
  assert.equal(ctx.cvFlowNodes().length, 0, 'ended root without active children leaves canvas');
});

test('runtime sentinel warns when a state machine invariant breaks', () => {
  const broken = {
    id: 'bad_sm', status: 'running', updatedAt: NOW, title: 'broken',
    items: [],
    stateMachine: { initial: 'missing', current: 'missing', source: 'explicit', states: [{ id: 's1', label: '阶段', kind: 'initial' }], transitions: [] },
  };
  const ctx = screen([broken]);
  ctx.renderScreen();
  assert.match(ctx.markup, /cv-sentinel-bar/);
});

test('state machine rendering does not inflate Agent counts, escapes markup and never creates backend actions', () => {
  const ctx = screen([{ id: 'p', agent: 'codex', status: 'running', updatedAt: NOW, title: 'task', items: [
    { id: 'i', group: '<module> / "child"', status: 'doing', text: '<unsafe>' },
  ] }]);
  ctx.renderScreen();
  assert.equal(ctx.cvCards().length, 1);
  assert.equal((ctx.markup.match(/class="cv-card /g) || []).length, 3, '1 root anchor + 1 derived stage + 1 terminal');
  assert.match(ctx.markup, />1<\/b>在跑/);
  assert.match(ctx.markup, /&lt;unsafe>/);
  assert.doesNotMatch(ctx.markup, /data-act=|<unsafe>|<module>/);
});

test('screen primary running count matches root tasks and lists child agents separately', () => {
  const ctx = screen([
    { id: 'p', status: 'running', updatedAt: NOW, title: 'parent', items: [] },
    { id: 'k1', parentId: 'p', status: 'running', updatedAt: NOW, title: 'child one', items: [] },
    { id: 'k2', parentId: 'p', status: 'running', updatedAt: NOW, title: 'child two', items: [] },
    { id: 'orphan', parentId: 'missing', status: 'running', updatedAt: NOW, title: 'orphan', items: [] },
    { id: 'wait-parent', status: 'running', updatedAt: NOW, title: 'parent of waiting child', items: [] },
    { id: 'wait-child', parentId: 'wait-parent', status: 'waiting', waitSince: NOW, updatedAt: NOW, title: 'waiting child', items: [] },
  ]);
  ctx.renderScreen();
  assert.match(ctx.markup, />2<\/b>在跑/, 'only parent and orphan count as running roots');
  assert.match(ctx.markup, />2<\/b>子 agent/, 'child agents have a separate count');
  assert.match(ctx.markup, />1<\/b>项等你/, 'waiting jump includes actual waiting child sessions');
  ctx.run('CV.tasksOpen=true'); ctx.renderScreen();
  assert.match(ctx.markup, /class="cv-pop cv-tasks-pop"[\s\S]*parent of waiting child/);
});

test('state node coordinates survive save and reload cleanly', () => {
  const owner = { id: 'p', status: 'running', updatedAt: NOW, items: [{ id: 'i1', text: 'step 1', status: 'doing' }] };
  const ctx = screen([owner]);
  const st = ctx.cvFlowNodes().find(n => n.nodeType === 'state');
  ctx.run(`CV.pos.set(${JSON.stringify(st.id)}, {x:123,y:456});CV.pos.set('deleted', {x:0,y:0})`);
  const markup = ctx.cvStateNodeCard(st);
  assert.match(markup, /step 1/);
  let saved;
  ctx.setTimeout = fn => { fn(); return 1; };
  ctx.clearTimeout = () => {};
  ctx.store.set = (_, value) => { saved = value; };
  ctx.cvSave();
  assert.deepEqual(plain(saved.pos[st.id]), { x: 123, y: 456 });
  assert.equal(saved.pos.deleted, undefined);
  const restored = screen([owner]);
  restored.store.get = () => saved;
  restored.cvLoad();
  assert.match(restored.cvStateNodeCard(st), /left:123px;top:456px/);
});

test('finished tasks leave the canvas without changing source data', () => {
  const owner = { id: 'p', status: 'running', updatedAt: NOW, title: 'work', items: [{ id: 'i', group: '阶段', text: 'current', status: 'doing' }] };
  const ctx = screen([owner]);
  assert.equal(ctx.cvFlowNodes().length, 3, 'root + stage + terminal');
  owner.status = 'done'; owner.endedAt = NOW;
  assert.equal(ctx.cvCards().length, 0);
  assert.equal(ctx.S.sessions.get('p'), owner);
  assert.equal(owner.items[0].status, 'doing');
  ctx.renderScreen();
  assert.match(ctx.markup, /scr-idle/);
  assert.doesNotMatch(ctx.markup, /class="cv-world/);
  assert.doesNotMatch(ctx.markup, /data-cv="history"|已结束 1/);
});

test('finished parent context never projects stale state nodes or resurrects an archived parent', () => {
  const parent = { id: 'p', status: 'done', endedAt: NOW, title: 'finished parent', items: Array.from({ length: 20 }, (_, i) => ({ id: `i${i}`, text: 'done', status: 'done' })) };
  const child = { id: 'kid', parentId: 'p', status: 'running', updatedAt: NOW, title: 'still working', items: [] };
  const ctx = screen([parent, child]);
  assert.equal(ctx.cvCards().length, 2);
  assert.equal(ctx.cvFlowNodes().filter(n => n.ownerId === 'p').length, 0);
  parent.archived = true;
  assert.deepEqual(plain(ctx.cvCards().map(s => s.id)), ['kid']);
});

test('ended results remain in data but have no history surface on the big screen', () => {
  const sessions = Array.from({ length: 35 }, (_, i) => ({ id: `ended${i}`, status: 'done', endedAt: NOW - i, title: `ended ${i}`, items: [], summary: 'result' }));
  const ctx = screen(sessions);
  ctx.run('CV.history=true'); // even a stale in-memory choice cannot restore removed UI
  ctx.renderScreen();
  assert.doesNotMatch(ctx.markup, /data-cv="history"|class="cv-history-entry"|class="cv-card /);
  assert.equal(ctx.S.sessions.size, 35);
  assert.equal(ctx.S.sessions.get('ended0').summary, 'result');
  const header = ctx.markup.match(/<header class="scr-h">([\s\S]*?)<\/header>/)[1];
  assert.match(header, /data-scr-date/, 'empty screens also keep the clock in the top-right');
  assert.equal((ctx.markup.match(/data-scr-clk/g) || []).length, 1);
});

test('a new sub-agent card lands to the right of its parent, below any card already there', () => {
  const ctx = screen();
  const parent = { x: 0, y: 0, w: 380, h: 300 };
  assert.deepEqual(plain(ctx.cvPlaceNear([parent], parent, 380, 100)), { x: 452, y: 0 });
  assert.deepEqual(plain(ctx.cvPlaceNear([parent, { x: 452, y: 0, w: 380, h: 100 }], parent, 380, 100)), { x: 452, y: 124 });
});

test('the edge from a parent to its sub-agent leaves from the side that faces the child', () => {
  const ctx = screen();
  const a = { x: 0, y: 0, w: 380, h: 100 };
  assert.equal(ctx.cvEdgePath(a, { x: 452, y: 0, w: 380, h: 100 }), 'M380 26 C420 26 412 26 452 26');
  assert.equal(ctx.cvEdgePath(a, { x: -452, y: 0, w: 380, h: 100 }), 'M0 26 C-40 26 -32 26 -72 26');
  assert.equal(ctx.cvEdgePath(a, { x: 0, y: 140, w: 380, h: 100 }), 'M190 100 C190 140 190 100 190 140');
  assert.equal(ctx.cvEdgePath(a, { x: 0, y: -140, w: 380, h: 100 }), 'M190 0 C190 -40 190 0 190 -40');
});

test('tidy layout keeps each parent with its sub-agents and never overlaps', () => {
  const ctx = screen();
  const nodes = [
    { id: 'p', parentId: '', w: 380, h: 300 }, { id: 'k1', parentId: 'p', w: 380, h: 100 }, { id: 'k2', parentId: 'p', w: 380, h: 120 },
    { id: 'q', parentId: '', w: 380, h: 200 }, { id: 'r', parentId: '', w: 380, h: 200 }, { id: 'lost', parentId: 'gone', w: 380, h: 90 },
  ];
  const pos = plain([...ctx.cvArrangeLayout(nodes, 1280)]);
  const at = Object.fromEntries(pos);
  assert.deepEqual(at.p, { x: 0, y: 0 });
  assert.deepEqual(at.k1, { x: 452, y: 0 });
  assert.deepEqual(at.k2, { x: 452, y: 124 });
  for (const id of ['q', 'r', 'lost']) assert.equal(at[id].x, 0, 'independent sessions start from the same left edge');
  assert.ok(at.q.y >= 348, 'the next root starts below the complete preceding lane');
  assert.equal(pos.length, nodes.length, 'every card gets a spot, including one whose parent is not on the canvas');
  const rects = nodes.map(n => ({ ...at[n.id], w: n.w, h: n.h }));
  for (let i = 0; i < rects.length; i++) for (let j = i + 1; j < rects.length; j++) assert.equal(apart(rects[i], rects[j]), true, `${nodes[i].id} is too close to ${nodes[j].id}`);
  assert.ok(Math.max(...rects.map(r => r.x + r.w)) <= 1260, 'stays inside the window width');
});

test('tidy lays out full recursive branches with spacing and keeps even a cyclic component visible', () => {
  const ctx = screen();
  const nodes = [
    { id: 'leaf', parentId: 'child', w: 320, h: 180 }, { id: 'child', parentId: 'p', w: 320, h: 140 },
    { id: 'sibling', parentId: 'p', w: 320, h: 100 }, { id: 'p', w: 380, h: 80 }, { id: 'q', w: 380, h: 130 },
    { id: 'cycle-a', parentId: 'cycle-b', w: 320, h: 100 }, { id: 'cycle-b', parentId: 'cycle-a', w: 320, h: 100 },
  ];
  const pos = Object.fromEntries(plain([...ctx.cvArrangeLayout(nodes, 1280)]));
  assert.equal(Object.keys(pos).length, nodes.length);
  assert.ok(pos.child.x >= pos.p.x + 380 + 72);
  assert.ok(pos.leaf.x >= pos.child.x + 320 + 72);
  const rects = nodes.map(n => ({ ...pos[n.id], w: n.w, h: n.h }));
  for (let i = 0; i < rects.length; i++) for (let j = i + 1; j < rects.length; j++) assert.equal(apart(rects[i], rects[j]), true, `${nodes[i].id} overlaps ${nodes[j].id}`);
});

test('the canvas renders only active state machine cards', () => {
  const ctx = screen([
    { id: 'a', agent: 'codex', status: 'running', createdAt: 2, updatedAt: NOW, title: 'task a', items: [] },
    { id: 'w', agent: 'kiro', status: 'waiting', createdAt: 1, waitSince: NOW - 3 * MIN, updatedAt: NOW, title: 'task w', statusNote: 'delete the cache?', items: [] },
    { id: 'e', agent: 'kiro', status: 'done', createdAt: 0, endedAt: NOW - MIN, updatedAt: 0, title: 'task e', summary: 'all green', items: [] },
  ]);
  ctx.renderScreen();
  assert.equal((ctx.markup.match(/class="cv-card [^"]*sm-root/g) || []).length, 2);
  assert.equal((ctx.markup.match(/class="cv-card [^"]*sm-node/g) || []).length, 4);
  assert.doesNotMatch(ctx.markup, /data-cv="history"/);
  assert.match(ctx.markup, /class="scr warn"/);
  assert.match(ctx.markup, /delete the cache\?/);
  assert.match(ctx.markup, /data-cv="wait"/);
  assert.match(ctx.markup, /visibility:hidden/, 'cards without a stored spot wait for the layout pass');
});

test('stored card spots are used as they are and an empty board shows the clock', () => {
  const ctx = screen([{ id: 'a', agent: 'codex', status: 'running', createdAt: 2, updatedAt: NOW, title: 'task a', items: [] }]);
  ctx.run("CV.pos.set('a', { x: 40, y: 80 })");
  ctx.renderScreen();
  assert.match(ctx.markup, /left:40px;top:80px/);
  const idle = screen([]);
  idle.renderScreen();
  assert.match(idle.markup, /class="scr-idle"/);
  assert.doesNotMatch(idle.markup, /cv-world/);
});

function cameraScreen() {
  const ctx = screen([
    { id: 'a', status: 'running', updatedAt: NOW, items: [{id:'a-step',status:'doing'}] },
    { id: 'b', status: 'running', updatedAt: NOW, items: [{id:'b-step',status:'doing'}] },
  ]);
  const els = ['a', 'b'].map(id => ({ querySelector: () => null, dataset: { cvid: id }, offsetWidth: 380, offsetHeight: 180 }));
  ctx.document.querySelectorAll = selector => selector === '.cv-detail, .cv-history, .cv-history-error' ? [] : els;
  ctx.document.querySelector = selector => selector === '.scr-h' ? { offsetHeight: 56 } : null;
  let clock = 10000, nextId = 0;
  const timers = new Map();
  ctx.Date = class extends Date { static now() { return clock; } };
  ctx.setTimeout = (fn, delay) => { const id = ++nextId; timers.set(id, { fn, at: clock + delay }); return id; };
  ctx.clearTimeout = id => timers.delete(id);
  ctx.cvApply = ctx.cvSave = () => {};
  ctx.run("CV.nodes=new Map(cvFlowNodes().map(n=>[n.id,n]));CV.focusSid='b';CV.overview=false;CV.pos.set('a',{x:0,y:0});CV.pos.set('b',{x:2200,y:0});CV.view={x:100,y:100,z:1}");
  return {
    ctx, els, timers,
    time: value => { clock = value; },
    fire: () => { const [id, t] = [...timers].sort((a, b) => a[1].at - b[1].at)[0]; timers.delete(id); clock = t.at; t.fn(); },
  };
}

test('monitor, progress and route belong to the selected task on the first frame', () => {
  const tasks = ['A','B'].map(id=>({id,title:'Project '+id,status:'running',updatedAt:NOW,
    items:['doing','todo'].map((status,i)=>({id:'i'+i,text:id+' work '+i,status}))}));
  const ctx=screen(tasks);
  ctx.run("CV.focusSid='A'; CV.focusOwner='A:sm:st1'");
  ctx.renderScreen();
  const monitor=()=>ctx.markup.split('class="sm-focus monitor')[1].split('</div></div>')[0];
  assert.match(monitor(),/A work 0/);
  ctx.run("CV.focusSid='B'; cvRequestFocus()");
  ctx.renderScreen();
  assert.match(monitor(),/B work 0/);
  assert.doesNotMatch(monitor(),/A work 0/);
  ctx.cvOpenDetails('A:sm:st1');
  ctx.renderScreen();
  assert.match(monitor(),/B work 0/);
  ctx.run("CV.detail=null;CV.focusOwner='B:sm:st1'");
  tasks[1].items[0].status='done';
  tasks[1].items[1].status='doing';
  ctx.renderScreen();
  assert.match(monitor(),/B work 1/);
  assert.match(ctx.markup,/cv-task-cnt num">1\/2</);
  assert.match(monitor(),/第 2 步/);
  tasks[1].items[1].status='done';
  tasks[1].status='done';
  ctx.renderScreen();
  assert.match(ctx.markup,/cv-task-name">Project B</);
  assert.match(ctx.markup,/cv-task-cnt num">2\/2</);
  assert.doesNotMatch(ctx.markup,/class="sm-focus monitor[^]*?当前动作/);
});

test('recall cancels the previous root and tracks nested child transitions without a second event', () => {
  const tasks = ['old','project','sub','leaf'].map((id,i)=>({id,title:id,status:'running',updatedAt:NOW,
    parentId:i>1 ? ['project','sub'][i-2] : '',items:['doing','todo'].map((status,k)=>({id:'i'+k,text:id+' step '+k,status}))}));
  const ctx=screen(tasks);
  ctx.renderScreen();
  ctx.run("CV.focusOwner=CV.autoTarget='old:sm:st1';CV.followQueued='old';CV.pendingWait={id:'old'}");
  ctx.cvFocusRecall(tasks[3]);
  assert.equal(ctx.run('CV.focusSid'),'project');
  assert.equal(ctx.run('CV.autoTarget || CV.followQueued || CV.pendingWait'),null);
  ctx.renderScreen();
  const monitor=()=>ctx.markup.split('class="sm-focus monitor')[1].split('</div></div>')[0];
  assert.match(monitor(),/leaf step 0/);
  ctx.run("CV.focusOwner='leaf:sm:st1'");
  tasks[3].items[0].status='done';
  tasks[3].items[1].status='doing';
  ctx.renderScreen();
  assert.match(monitor(),/leaf step 1/);
  assert.equal(ctx.run('CV.focusOwner'),'leaf:sm:st2');
});

test('automatic current-session focus holds the viewport when its selected root ends', () => {
  const { ctx, timers, fire } = cameraScreen();
  ctx.renderScreen();
  const before=plain(ctx.run('CV.view'));
  ctx.S.sessions.get('b').status='done';ctx.S.sessions.get('b').endedAt=NOW;ctx.renderScreen();
  while(timers.size) fire();
  assert.equal(ctx.run('CV.focusSid'),'b','current scope does not select another project after completion');
  assert.deepEqual(plain(ctx.run('CV.view')),before);
  ctx.S.sessions.get('a').items=[{id:'new',status:'doing'}];ctx.renderScreen();
  assert.deepEqual(plain(ctx.run('CV.view')),before);
});

test('legacy saved canvases upgrade once while the current layout schema keeps a matching topology', () => {
  const task = { id: 'a', status: 'running', updatedAt: NOW, items: [] };
  const saved = { pos: { a: { x: 9000, y: 7000 } }, view: { x: 0, y: 0, z: .25 } };
  const old = screen([task]);
  old.store.get = () => saved;
  old.cvLoad(); old.renderScreen();
  assert.equal(old.run('CV.migrateLayout'), true);
  assert.deepEqual(plain(old.run("CV.pos.get('a')")), saved.pos.a, 'v2 coordinates remain intact until actual overlap is measured');
  const current = screen([task]);
  current.store.get = () => ({ ...saved, layoutVersion: 3, topology: JSON.stringify([['a', '', false, false]]) });
  current.cvLoad(); current.renderScreen();
  assert.equal(current.run('CV.needsArrange'), false);
  assert.deepEqual(plain(current.run("CV.pos.get('a')")), saved.pos.a);
});

test('waiting structure and compact parent context request focus while ordinary text or progress do not', () => {
  const parent = { id: 'p', status: 'running', updatedAt: NOW, title: 'parent', items: [{ id: 'i', status: 'doing', text: 'step' }] };
  const child = { id: 'c', parentId: 'p', status: 'running', updatedAt: NOW, title: 'child', items: [] };
  const ctx = screen([parent, child]);
  ctx.renderScreen();
  ctx.run('CV.needsFocus=false');
  const initial = ctx.run('CV.topology');
  parent.title = 'renamed'; parent.items[0].text = 'changed text'; parent.items[0].spentMs = 5000;
  ctx.renderScreen();
  assert.equal(ctx.run('CV.needsFocus'), false);
  assert.equal(ctx.run('CV.topology'), initial);
  parent.status = 'waiting'; parent.statusNote = 'need a reply';
  ctx.renderScreen();
  assert.equal(ctx.run('CV.needsFocus'), true, 'a new question row changes the card structure');
  assert.match(ctx.markup, /class="cv-q"/);
  ctx.run('CV.needsFocus=false');
  parent.statusNote = 'a longer question';
  ctx.renderScreen();
  assert.equal(ctx.run('CV.needsFocus'), false, 'editing the question does not introduce another structure change');
  parent.status = 'running';
  ctx.renderScreen();
  assert.equal(ctx.run('CV.needsFocus'), false, 'removing a question does not retreat to a parent while its child has no doing step');
  ctx.run('CV.needsFocus=false');
  const beforeContextIds = plain([...ctx.run('CV.nodes.keys()')]).sort();
  parent.status = 'done'; parent.endedAt = NOW;
  ctx.renderScreen();
  assert.equal(ctx.run("CV.nodes.has('p')"), true, 'the live child retains the parent context card');
  assert.equal(ctx.run("CV.nodes.has('c')"), true);
  assert.equal(ctx.run("CV.nodes.get('p').canvasContext"), true);
  assert.equal(ctx.run('CV.needsFocus'), false, 'a compact ended parent does not move the camera without a current execution target');
});

test('explicit expansion and closing coalesce a camera update without globally rearranging the canvas', () => {
  const { ctx, timers, fire } = cameraScreen();
  let arranged=0,focused=0;
  ctx.cvArrange=()=>{arranged++;};ctx.cvFitView=()=>{focused++;};
  ctx.cvRequestFocus();ctx.cvRequestFocus();
  assert.equal(timers.size,1,'explicit scope/module requests share the existing timer');
  fire();fire();
  assert.equal(arranged,0,'expanding a card must not move other root tasks');assert.equal(focused,1);
  ctx.cvRequestFocus();fire();fire();assert.equal(arranged,0);assert.equal(focused,2);
  assert.match(html,/foldSlide\(row, open\);\s+if \(SCREEN\) cvRequestFocus\(\)/);
  assert.match(html,/case 'items-all':[\s\S]*?if \(SCREEN\) cvRequestFocus\(\)/);
});

test('overview suppresses automatic focus but preserves the existing explicit archive tidy queue', () => {
  const {ctx,fire}=cameraScreen();let arranged=0,focused=0;
  ctx.cvArrange=()=>{arranged++;ctx.run('CV.needsArrange=false');};ctx.cvFitView=()=>{focused++;};
  ctx.run('CV.overview=true;CV.needsFocus=true');ctx.cvNewContent(new Set(),false);fire();
  assert.equal(focused,0);assert.equal(arranged,0,'SSE never repositions the overview camera');
  ctx.cvRequestArrange();fire();fire();
  assert.equal(arranged,1,'successful archive retains its established automatic tidy contract in overview');
});

test('fit and arrange ignore outgoing morph ghosts', () => {
  const ctx = screen();
  const els = ['a', 'ghost'].map(id => ({ querySelector: () => null, dataset: { cvid: id }, offsetWidth: 380, offsetHeight: 100, style: {} }));
  const world = { classList: { add() {}, remove() {} }, querySelectorAll: () => els };
  ctx.document.querySelectorAll = () => els;
  ctx.document.querySelector = selector => selector === '.cv-world' ? world : null;
  ctx.run("CV.nodes.set('a',{id:'a'});CV.pos.set('a',{x:0,y:0});CV.pos.set('ghost',{x:10000,y:10000})");
  assert.equal(ctx.cvRects().length, 1);
  let measured;
  ctx.cvArrangeLayout = nodes => { measured = nodes; return new Map([['a', { x: 0, y: 0 }]]); };
  ctx.cvFitView = ctx.cvEdges = () => {};
  ctx.performance = { now: () => 0 }; ctx.requestAnimationFrame = () => 0;
  ctx.cvArrange();
  assert.deepEqual(plain(measured.map(n => n.id)), ['a']);
  assert.equal(els[1].style.left, undefined);
});

test('manual cleanup archive uses the shared tree contract and shows busy and failures', async () => {
  const owner = { id: 'ended', status: 'done', endedAt: NOW - 40 * MIN, updatedAt: NOW - 40 * MIN, title: 'finished', items: [] };
  const child = { id: 'stale', parentId: 'ended', status: 'running', updatedAt: NOW - 40 * MIN, title: 'stale child', items: [] };
  const ctx = screen([owner, child]);
  const calls = [];
  let finishArchive;
  ctx.fetch = (...args) => { calls.push(args); return new Promise(resolve => { finishArchive = () => resolve({ ok: true, json: async () => ({ sessions: [{ ...owner, archived: true }] }) }); }); };
  ctx.ingest = s => { Object.assign(owner, s); ctx.S.sessions.set(s.id, s); };
  ctx.run('CV.cleanup=true');
  const archive = ctx.cvArchive('ended');
  ctx.renderScreen();
  assert.match(ctx.markup, /data-cv="archive" data-owner-id="ended" disabled>归档中/);
  finishArchive(); await archive;
  assert.equal(ctx.run('CV.needsArrange'), true, 'manual archive requests tidy even when active topology is unchanged');
  assert.equal(calls.length, 1);
  assert.equal(calls[0][0], '/api/sessions/ended/archive');
  assert.equal(calls[0][1].method, 'POST');
  assert.deepEqual(JSON.parse(calls[0][1].body), { archived: true });
  ctx.renderScreen();
  assert.doesNotMatch(ctx.markup, /class="cv-history-entry"/);
  owner.archived = false;
  ctx.run('CV.needsArrange=false');
  ctx.S.sessions.set(owner.id, owner);
  ctx.fetch = async () => { throw new Error('offline'); };
  await ctx.cvArchive('ended'); ctx.renderScreen();
  assert.match(ctx.markup, /role="alert">归档没成功：offline/);
  assert.equal(owner.archived, false);
  assert.equal(ctx.run('CV.needsArrange'), false, 'a failed archive does not request tidy');
  assert.match(ctx.markup, /data-cv="archive" data-owner-id="ended" >归档/);
  assert.match(html, /\.cleanup-entry:hover \.cleanup-archive/);
  assert.match(html, /\.cleanup-entry:focus-within \.cleanup-archive/);
});

test('new off-screen tasks adjust only the camera without requiring tidy', () => {
  const { ctx, els, fire } = cameraScreen();
  const before = plain(ctx.run('[...CV.pos]'));
  assert.equal(ctx.cvHeaderVisible(els[1]), false);
  ctx.cvNewContent(new Set(['b']), false);
  fire();
  assert.equal(ctx.cvHeaderVisible(els[1]), true, 'the new task title is visible after camera fit');
  assert.deepEqual(plain(ctx.run('[...CV.pos]')), before, 'all hand-placed cards keep their exact positions');
});

test('very distant new cards keep their title visible at minimum zoom, including a very tall card', () => {
  for (const height of [180, 20000]) {
    const { ctx, els, fire } = cameraScreen();
    els[1].offsetHeight = height;
    ctx.run("CV.pos.set('b',{x:20000,y:20000})");
    const before = plain(ctx.run('[...CV.pos]'));
    ctx.cvNewContent(new Set(['b']), false);
    fire();
    assert.ok(ctx.run('CV.view.z') >= 1, 'selected current work remains readable instead of fitting every root at 25%');
    assert.equal(ctx.cvHeaderVisible(els[1]), true, `the ${height}px card is framed by its header`);
    assert.deepEqual(plain(ctx.run('[...CV.pos]')), before, 'fallback never rearranges user positions');
  }
});

test('new content waits for manual pan/drag/zoom to stop and coalesces incoming updates', () => {
  const { ctx, els, timers, fire, time } = cameraScreen();
  ctx.run('CV.interacting=true;CV.userAt=10000');
  ctx.cvNewContent(new Set(['b']), false);
  ctx.cvNewContent(new Set(['b']), false);
  assert.equal(timers.size, 1, 'one pending timer handles repeated data updates');
  fire();
  assert.equal(ctx.cvHeaderVisible(els[1]), false, 'a held drag must not be interrupted');
  time(10500); ctx.run('CV.interacting=false;CV.userAt=10500');
  fire();
  assert.equal(ctx.cvHeaderVisible(els[1]), false, 'recent pointer/scroll activity keeps its view for 1.2 seconds');
  fire();
  assert.equal(ctx.cvHeaderVisible(els[1]), true);
});

test('restored empty views recover while an existing useful view is retained and stale pending cards are ignored', () => {
  const { ctx, els, timers, fire } = cameraScreen();
  const useful = plain(ctx.run('CV.view'));
  ctx.cvNewContent(new Set(['a', 'b']), true);
  assert.equal(timers.size, 0, 'a restored view with a visible task is not replaced');
  assert.deepEqual(plain(ctx.run('CV.view')), useful);
  ctx.run('CV.view={x:-5000,y:-5000,z:2.5}');
  ctx.cvNewContent(new Set(), true);
  fire();
  assert.equal(els.some(ctx.cvHeaderVisible), true, 'a blank restored camera recovers without tidy');
  ctx.run('CV.view={x:100,y:100,z:1}');
  ctx.cvNewContent(new Set(['b']), false);
  ctx.run("CV.nodes.delete('b')");
  fire();
  assert.deepEqual(plain(ctx.run('CV.view')), useful, 'a task removed before the deferred fit does not move the camera');
});

test('task refresh preserves tidy animation and a repeated tidy replaces its cleanup timer', () => {
  const ctx = screen([{ id: 'a', agent: 'codex', status: 'running', createdAt: 2, updatedAt: NOW, title: 'task a', items: [] }]);
  const timers = new Map();
  let timerId = 0, clock = 0;
  const card = { querySelector: () => null, dataset: { cvid: 'a' }, offsetWidth: 380, offsetHeight: 100, style: {} };
  const makeWorld = () => {
    const classes = new Set(['cv-world']);
    return { classes, classList: { add: c => classes.add(c), remove: c => classes.delete(c) }, querySelectorAll: () => [card] };
  };
  let world = makeWorld();
  ctx.document.querySelector = selector => selector === '.cv-world' ? world : null;
  ctx.performance = { now: () => clock };
  ctx.requestAnimationFrame = () => 1;
  ctx.setTimeout = (fn, delay) => { const id = ++timerId; timers.set(id, { fn, at: clock + delay }); return id; };
  ctx.clearTimeout = id => timers.delete(id);
  ctx.cvEdges = ctx.cvFitView = ctx.cvLayout = () => {};
  ctx.morph = (_, markup) => {
    ctx.markup = markup;
    // A task refresh applies the newly rendered class, as patchNode does.
    const renderedClass = markup.match(/class="(cv-world[^\"]*)"/)[1];
    world.classes.clear();
    renderedClass.split(' ').forEach(c => world.classes.add(c));
    return [];
  };
  ctx.cvArrange();
  ctx.renderScreen();
  assert.equal(world.classes.has('arranging'), true, 'a task refresh must not cancel the card transition');
  clock = 200;
  ctx.cvArrange();
  assert.equal(timers.size, 1, 'the previous cleanup must not stop a newer tidy');
  assert.equal([...timers.values()][0].at, 680);
  // If all cards leave and the canvas is rebuilt, cleanup targets the current world.
  world = makeWorld();
  ctx.renderScreen();
  assert.equal(world.classes.has('arranging'), true);
  [...timers.values()][0].fn();
  assert.equal(world.classes.has('arranging'), false, 'the current canvas is cleaned up');
  ctx.renderScreen();
  assert.doesNotMatch(ctx.markup, /cv-world[^\"]*arranging/, 'later task updates must not restore a finished animation');
});

function items(flags) {
  const ctx = {
    ...flags, ITEMS_LONG: undefined, S: { open: new Set(), justDone: new Set() },
    esc: s => String(s ?? ''), finished: it => ['done', 'skipped'].includes(it.status), sicon: () => '', modHead: () => '',
    itemMs: () => ({ ms: 0, approx: false }), dur: () => '0s', IC: { chev: '', copy: '', undoArrow: '', skip: '' },
  };
  vm.createContext(ctx);
  vm.runInContext(html.slice(html.indexOf('const ITEMS_LONG'), html.indexOf('function cardHtml')), ctx);
  return ctx;
}
const longSession = () => ({ id: 's', status: 'running', items: Array.from({ length: 63 }, (_, i) => ({ id: `i${i}`, text: `step ${i}`, status: i < 35 ? 'done' : i === 35 ? 'doing' : 'todo' })) });

test('the canvas folds a long checklist the same way the float window does', () => {
  for (const flags of [{ FLOAT: true, SCREEN: false }, { FLOAT: false, SCREEN: true }]) {
    const out = items(flags).itemsHtml(longSession());
    assert.match(out, /前面 34 项已完成/, JSON.stringify(flags));
    assert.match(out, /后面还有 \d+ 项/);
    assert.ok((out.match(/class="it-s /g) || []).length <= 6, 'only the rows around the current step stay open');
  }
  const panel = items({ FLOAT: false, SCREEN: false }).itemsHtml(longSession());
  assert.equal((panel.match(/class="it-s /g) || []).length, 63, 'the panel detail still lists every item');
});
