const { test } = require('node:test');
const assert = require('node:assert/strict');
const TickStateMachine = require('./state-machine.js');

test('derived history adds a return without changing the plan; a later forward step keeps it', () => {
  const session = { id:'s', status:'running', items:[], stateMachine:{
    source:'derived', initial:'a', current:'b',
    states:[{id:'a',kind:'initial'},{id:'b',kind:'active'},{id:'end',kind:'terminal'}],
    transitions:[{from:'a',to:'b',event:'next'},{from:'b',to:'end',event:'finish'}], history:[],
  }};
  const graph = () => TickStateMachine.buildCanvasStateMachines([session]);
  const base = graph();
  assert.equal(base.edges.filter(e=>e.observed).length,0);
  const history = session.stateMachine.history;
  history.push({from:'end',to:'a',event:'sync',at:1},{from:'a',to:'b',event:'sync',at:2});
  let back = graph().edges.filter(e=>e.observed);
  assert.equal(back.length,1);
  assert.deepEqual([back[0].fromId,back[0].toId,back[0].observed.reason],['s:sm:end','s:sm:a','reopen']);
  assert.deepEqual(graph().nodes.map(n=>n.col),base.nodes.map(n=>n.col));
  assert.equal(session.stateMachine.transitions.length,2);
  history.push({from:'b',to:'a',event:'sync',at:3},{from:'a',to:'b',event:'sync',at:4},
    {from:'b',to:'a',event:'sync',at:5},{from:'removed',to:'a',event:'sync',at:6});
  back = graph().edges.filter(e=>e.observed);
  assert.equal(back.length,1);
  assert.equal(back[0].kind,'history');
  assert.equal(back[0].active,false);
  assert.deepEqual(back[0].observed,{reason:'return',count:2,at:5});
  session.stateMachine.source='explicit';
  session.stateMachine.transitions.push({from:'b',to:'a',event:'sync'});
  assert.equal(graph().edges.filter(e=>e.kind==='history').length,0);
  assert.equal(graph().edges.find(e=>e.observed).event,'sync');
});

const overlap = (a, b) => a.x < b.x + b.w && a.x + a.w > b.x && a.y < b.y + b.h && a.y + a.h > b.y;

test('inspectStateMachine catches structural corruption such as missing initial/current, duplicates and orphan edges', () => {
  const valid = {
    initial: 'plan',
    current: 'verify',
    states: [
      { id: 'plan', label: '规划', kind: 'initial' },
      { id: 'work', label: '实施', kind: 'active' },
      { id: 'verify', label: '验证', kind: 'active' },
      { id: 'done', label: '完成', kind: 'terminal' },
    ],
    transitions: [
      { from: 'plan', to: 'work', event: 'start' },
      { from: 'work', to: 'verify', event: 'submit' },
      { from: 'verify', to: 'work', event: 'retry' },
      { from: 'verify', to: 'done', event: 'pass' },
    ],
  };
  assert.deepEqual(TickStateMachine.inspectStateMachine(valid), { ok: true, issues: [] });

  const broken = structuredClone(valid);
  broken.current = 'ghost_cur';
  broken.transitions.push({ from: 'work', to: 'ghost_to', event: 'bad' });
  const res = TickStateMachine.inspectStateMachine(broken);
  assert.equal(res.ok, false);
  assert.ok(res.issues.some(m => m.includes('missing_current:ghost_cur')));
  assert.ok(res.issues.some(m => m.includes('orphan_to:ghost_to')));
});

test('ensureSessionStateMachine degrades legacy items deterministically and preserves explicit graphs', () => {
  const legacy = {
    id: 's1',
    status: 'running',
    items: [
      { id: 'i1', text: '读源码', status: 'done' },
      { id: 'i2', text: '写接口', status: 'doing' },
      { id: 'i3', text: '跑单测', status: 'todo' },
    ],
  };
  const sm = TickStateMachine.ensureSessionStateMachine(legacy);
  assert.equal(sm.source, 'derived');
  assert.equal(sm.initial, 'st1');
  assert.equal(sm.current, 'st2');
  assert.equal(sm.states.length, 4);
  assert.deepEqual(TickStateMachine.inspectStateMachine(sm), { ok: true, issues: [] });

  const grouped = {
    id: 's2',
    status: 'running',
    items: [
      { id: 'a', group: '调研 / 后端', text: '查路由', status: 'done' },
      { id: 'b', group: '调研 / 后端', text: '查锁模型', status: 'done' },
      { id: 'c', group: '实施', text: '补状态机', status: 'doing' },
    ],
  };
  const smG = TickStateMachine.ensureSessionStateMachine(grouped);
  assert.equal(smG.states.map(s => s.label).join(','), '调研 / 后端,实施,完成');
  assert.equal(smG.current, 'st2');
  const analysis = TickStateMachine.analyzeStateMachine(grouped, smG);
  assert.equal(analysis.byStateItems.get('st1').length, 2);
  assert.equal(analysis.byStateItems.get('st2').length, 1);

  const empty = { id: 's3', status: 'planning', items: [] };
  const smEmpty = TickStateMachine.ensureSessionStateMachine(empty);
  assert.equal(smEmpty.current, 'plan');
  assert.deepEqual(TickStateMachine.inspectStateMachine(smEmpty), { ok: true, issues: [] });
});

test('buildCanvasStateMachines and layoutStateMachineGraph produce non-overlapping horizontal and vertical lanes', () => {
  const sessions = [
    {
      id: 'root_a',
      title: '构建可视化状态机',
      status: 'running',
      updatedAt: 1000,
      items: [
        { id: 'i1', text: '解析模型', status: 'done', stateId: 'init' },
        { id: 'i2', text: '校验图连通性', status: 'doing', stateId: 'verify' },
        { id: 'i3', text: '完成推送', status: 'todo', stateId: 'done' },
      ],
      stateMachine: {
        initial: 'init',
        current: 'verify',
        source: 'explicit',
        states: [
          { id: 'init', label: '初始化', kind: 'initial' },
          { id: 'build', label: '实现', kind: 'normal' },
          { id: 'verify', label: '验证', kind: 'normal' },
          { id: 'done', label: '已交付', kind: 'terminal' },
          { id: 'fail', label: '已失败', kind: 'error' },
        ],
        transitions: [
          { id: 't1', from: 'init', to: 'build', event: 'start' },
          { id: 't2', from: 'build', to: 'verify', event: 'check' },
          { id: 't3', from: 'verify', to: 'build', event: 'retry' },
          { id: 't4', from: 'verify', to: 'done', event: 'pass' },
          { id: 't5', from: 'verify', to: 'fail', event: 'abort' },
        ],
        history: [{ at: 900, from: 'init', to: 'build', event: 'start' }, { at: 950, from: 'build', to: 'verify', event: 'check' }],
      },
    },
    {
      id: 'root_b',
      title: '旧格式兼容任务',
      status: 'waiting',
      updatedAt: 980,
      items: [
        { id: 'j1', text: '第一步', status: 'done' },
        { id: 'j2', text: '等确认', status: 'doing' },
      ],
    },
  ];

  const { nodes, edges } = TickStateMachine.buildCanvasStateMachines(sessions);
  assert.equal(nodes.filter(n => n.nodeType === 'session').length, 2);
  assert.equal(nodes.filter(n => n.nodeType === 'state').length, 8);
  const backEdge = edges.find(e => e.event === 'retry');
  assert.equal(backEdge.backEdge, true);
  assert.equal(edges.find(e => e.event === 'pass').active, true);
  assert.equal(edges.find(e => e.event === 'start').traversed, true);

  for (const dir of ['horizontal', 'vertical']) {
    const pos = TickStateMachine.layoutStateMachineGraph(nodes, dir);
    const rects = nodes.map(n => {
      const p = pos.get(n.id);
      const w = n.nodeType === 'session' ? TickStateMachine.SM_ROOT_W : TickStateMachine.SM_NODE_W;
      const h = n.nodeType === 'session' ? TickStateMachine.SM_ROOT_H : TickStateMachine.SM_NODE_H;
      return { id: n.id, x: p.x, y: p.y, w, h };
    });
    for (let i = 0; i < rects.length; i++) {
      for (let j = i + 1; j < rects.length; j++) {
        assert.equal(overlap(rects[i], rects[j]), false, `${dir}: ${rects[i].id} overlaps ${rects[j].id}`);
      }
    }
  }
});

test('stateEdgeGeometry generates forward, elevated back-edge, and self-loop SVG curves with label coordinates', () => {
  const a = { x: 0, y: 0, w: 248, h: 120 };
  const b = { x: 320, y: 0, w: 248, h: 120 };
  const fwd = TickStateMachine.stateEdgeGeometry(a, b, { backEdge: false, direction: 'horizontal' });
  assert.match(fwd.d, /^M248 60 C/);
  assert.ok(fwd.lx > 248 && fwd.lx < 320);

  const back = TickStateMachine.stateEdgeGeometry(b, a, { backEdge: true, direction: 'horizontal' });
  assert.match(back.d, /^M444 0 C/);
  assert.ok(back.ly < 0, 'back-edge label floats cleanly above cards');

  const loop = TickStateMachine.stateEdgeGeometry(a, a, { selfLoop: true });
  assert.match(loop.d, /^M.* C/);
  assert.ok(loop.ly < 0);
});
