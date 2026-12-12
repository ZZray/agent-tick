// @ts-check
'use strict';

/**
 * Tick 大屏可视化状态机核心模块（纯逻辑，同时服务浏览器运行与 Node 单元测试）。
 * 负责：状态机投影、兜底线性推导、拓扑分层布局（支持前向边与回边弧线）、运行时不变量自检。
 */
(function (root, factory) {
  const mod = factory();
  if (typeof module === 'object' && module.exports) {
    module.exports = mod;
  }
  root.TickStateMachine = mod;
})(typeof globalThis !== 'undefined' ? globalThis : window, function () {
  /** @typedef {'initial'|'active'|'waiting'|'blocked'|'terminal'|'error'} StateKind */
  /** @typedef {{ id: string, label: string, kind: StateKind, note?: string }} StateNode */
  /** @typedef {{ id?: string, from: string, to: string, event: string, guard?: string }} StateEdge */
  /** @typedef {{ at: number, from: string, to: string, event: string, trigger?: string }} StateTransitionLog */
  /** @typedef {{ version?: number, source?: 'explicit'|'derived', initial: string, current: string, states: StateNode[], transitions: StateEdge[], history?: StateTransitionLog[], updatedAt?: number }} StateMachine */

  const SM_NODE_W = 248;
  const SM_NODE_H = 112;
  const SM_ROOT_W = 300;
  const SM_ROOT_H = 116;
  const SM_GAP_X = 78;
  const SM_GAP_Y = 34;
  const SM_LANE_GAP = 72;

  /**
   * 校验运行时状态机拓扑一致性，捕获孤儿边、无效 current 或损坏坐标（Layer 5 运行时哨兵）。
   * @param {StateMachine|null|undefined} sm
   * @returns {{ ok: boolean, issues: string[] }}
   */
  function inspectStateMachine(sm) {
    /** @type {string[]} */
    const issues = [];
    if (!sm || !Array.isArray(sm.states) || sm.states.length === 0) {
      return { ok: false, issues: ['empty_states'] };
    }
    const ids = new Set();
    for (const st of sm.states) {
      if (!st || typeof st.id !== 'string' || !st.id) {
        issues.push('invalid_state_id');
      } else if (ids.has(st.id)) {
        issues.push('duplicate_state:' + st.id);
      } else {
        ids.add(st.id);
      }
    }
    if (!ids.has(sm.initial)) issues.push('missing_initial:' + sm.initial);
    if (sm.current && !ids.has(sm.current)) issues.push('missing_current:' + sm.current);
    for (const tr of sm.transitions || []) {
      if (!ids.has(tr.from)) issues.push('orphan_from:' + tr.from);
      if (!ids.has(tr.to)) issues.push('orphan_to:' + tr.to);
    }
    return { ok: issues.length === 0, issues };
  }

  /**
   * 为演示数据或未附带 stateMachine 的快照提供确定的前端线性兜底，保证展示口径与后端一致。
   * @param {any} s
   * @returns {StateMachine}
   */
  function ensureSessionStateMachine(s) {
    if (s && s.stateMachine && inspectStateMachine(s.stateMachine).ok) {
      return s.stateMachine;
    }
    const items = Array.isArray(s?.items) ? s.items : [];
    if (!items.length) {
      const ended = s && ['done', 'failed', 'cancelled'].includes(s.status);
      return {
        version: 1,
        source: 'derived',
        initial: 'plan',
        current: ended ? 'done' : 'plan',
        states: [
          { id: 'plan', label: '写清单', kind: 'initial' },
          { id: 'done', label: s?.status === 'failed' ? '失败' : '完成', kind: s?.status === 'failed' ? 'error' : 'terminal' },
        ],
        transitions: [{ id: 'e1', from: 'plan', to: 'done', event: 'finish' }],
        history: [],
      };
    }
    /** @type {{ id: string, label: string, items: any[] }[]} */
    const buckets = [];
    const hasGroups = items.some(it => String(it.group || '').trim() !== '');
    if (hasGroups) {
      for (const it of items) {
        const label = String(it.group || '').trim() || '常规步骤';
        if (buckets.length && buckets[buckets.length - 1].label === label) {
          buckets[buckets.length - 1].items.push(it);
        } else {
          buckets.push({ id: `st${buckets.length + 1}`, label, items: [it] });
        }
      }
    } else if (items.length <= 16) {
      items.forEach((it, i) => buckets.push({ id: `st${i + 1}`, label: String(it.text || `步骤 ${i + 1}`), items: [it] }));
    } else {
      const chunk = Math.ceil(items.length / 16);
      for (let i = 0; i < items.length; i += chunk) {
        const slice = items.slice(i, i + chunk);
        buckets.push({ id: `st${buckets.length + 1}`, label: `阶段 ${buckets.length + 1}（#${i + 1}–#${i + slice.length}）`, items: slice });
      }
    }
    /** @type {StateNode[]} */
    const states = buckets.map((b, i) => ({ id: b.id, label: b.label, kind: i === 0 ? 'initial' : 'active' }));
    const endedFailed = s?.status === 'failed';
    states.push({ id: 'done', label: endedFailed ? '失败' : '完成', kind: endedFailed ? 'error' : 'terminal' });
    /** @type {StateEdge[]} */
    const transitions = [];
    for (let i = 0; i < states.length - 1; i++) {
      transitions.push({ id: `e${i + 1}`, from: states[i].id, to: states[i + 1].id, event: i === states.length - 2 ? 'finish' : 'next' });
    }
    let current = states[0].id;
    if (s && ['done', 'failed', 'cancelled'].includes(s.status)) {
      current = 'done';
    } else {
      const findState = pred => {
        for (const b of buckets) if (b.items.some(pred)) return b.id;
        return '';
      };
      current = findState(it => it.status === 'doing') || findState(it => it.status === 'blocked') || findState(it => it.status === 'todo') || states[Math.max(0, states.length - 2)].id;
    }
    return { version: 1, source: 'derived', initial: states[0].id, current, states, transitions, history: [] };
  }

  /**
   * 统计状态机中每个节点的已走过（visited）与绑定的条目进度。
   * @param {any} session
   * @param {StateMachine} sm
   */
  function analyzeStateMachine(session, sm) {
    const items = Array.isArray(session?.items) ? session.items : [];
    const visited = new Set([sm.initial, sm.current].filter(Boolean));
    const traversedEdges = new Set();
    let lastEdgeKey = '';
    for (const h of sm.history || []) {
      if (h.from) visited.add(h.from);
      if (h.to) visited.add(h.to);
      if (h.from && h.to) {
        const key = `${h.from}->${h.to}:${h.event || ''}`;
        traversedEdges.add(`${h.from}->${h.to}`);
        lastEdgeKey = key;
      }
    }
    // 对线性推导或带绑定条目的状态：已有 done/doing 的节点也标为已触达
    /** @type {Map<string, any[]>} */
    const byStateItems = new Map(sm.states.map(st => [st.id, []]));
    if (sm.source === 'derived' && !items.some(it => it.stateId)) {
      const stages = sm.states.filter(st => st.kind !== 'terminal' && st.kind !== 'error');
      const hasGroups = items.some(it => String(it.group || '').trim() !== '');
      if (hasGroups) {
        const byLabel = new Map(stages.map(st => [st.label, st.id]));
        items.forEach(it => {
          const id = byLabel.get(String(it.group || '').trim() || '常规步骤') || stages[0]?.id;
          if (id) byStateItems.get(id)?.push(it);
        });
      } else {
        const chunk = Math.max(1, Math.ceil(items.length / Math.max(1, stages.length)));
        items.forEach((it, idx) => {
          const target = stages[Math.min(Math.floor(idx / chunk), Math.max(0, stages.length - 1))];
          if (target) byStateItems.get(target.id)?.push(it);
        });
      }
    } else {
      for (const it of items) {
        if (it.stateId) byStateItems.get(it.stateId)?.push(it);
      }
    }
    for (const [sid, list] of byStateItems) {
      if (list.some(it => ['doing', 'done', 'skipped', 'blocked'].includes(it.status))) {
        visited.add(sid);
      }
    }
    return { visited, traversedEdges, lastEdgeKey, byStateItems };
  }

  /**
   * 为单个会话构建大屏画布节点与边投影：
   * - 1 张会话摘要锚卡（${sid}）
   * - N 张状态节点卡（${sid}:sm:${stateId}）
   * - 有向迁移边（含回边弧度标记），并给出分层坐标 suggestions。
   * @param {any[]} sessions
   */
  function buildCanvasStateMachines(sessions) {
    /** @type {any[]} */
    const nodes = [];
    /** @type {any[]} */
    const edges = [];

    for (const s of sessions || []) {
      const sm = ensureSessionStateMachine(s);
      const analysis = analyzeStateMachine(s, sm);
      const rootNode = {
        id: s.id,
        nodeType: 'session',
        parentId: s.parentId || '',
        sessionId: s.id,
        session: s,
        stateMachine: sm,
        title: s.title,
        status: s.status,
        updatedAt: s.updatedAt,
      };
      nodes.push(rootNode);

      // BFS topological layering from initial so forward transitions flow left-to-right (or top-to-bottom)
      /** @type {Map<string, number>} */
      const rank = new Map([[sm.initial, 0]]);
      /** @type {Map<string, string[]>} */
      const adj = new Map(sm.states.map(st => [st.id, []]));
      for (const tr of sm.transitions || []) {
        adj.get(tr.from)?.push(tr.to);
      }
      const q = [sm.initial];
      for (let i = 0; i < q.length; i++) {
        const u = q[i];
        const r = rank.get(u) || 0;
        for (const v of adj.get(u) || []) {
          if (!rank.has(v)) {
            rank.set(v, r + 1);
            q.push(v);
          }
        }
      }
      let maxRank = 0;
      for (const st of sm.states) {
        if (!rank.has(st.id)) rank.set(st.id, maxRank + 1);
        maxRank = Math.max(maxRank, rank.get(st.id) || 0);
      }
      // 终态 / 错误态靠后对齐一列，视觉读起来像收口
      for (const st of sm.states) {
        if ((st.kind === 'terminal' || st.kind === 'error') && (rank.get(st.id) || 0) < maxRank) {
          rank.set(st.id, maxRank);
        }
      }
      /** @type {Map<number, StateNode[]>} */
      const cols = new Map();
      for (const st of sm.states) {
        const c = rank.get(st.id) || 0;
        if (!cols.has(c)) cols.set(c, []);
        cols.get(c)?.push(st);
      }

      for (const st of sm.states) {
        const items = analysis.byStateItems.get(st.id) || [];
        const isCurrent = sm.current === st.id;
        const isVisited = analysis.visited.has(st.id);
        const col = rank.get(st.id) || 0;
        const siblings = cols.get(col) || [st];
        const row = siblings.indexOf(st);
        const nodeId = `${s.id}:sm:${st.id}`;
        nodes.push({
          id: nodeId,
          nodeType: 'state',
          ownerId: s.id,
          parentId: st.id === sm.initial ? s.id : '',
          stateId: st.id,
          state: st,
          kind: st.kind,
          title: st.label,
          items,
          isCurrent,
          isVisited,
          col,
          row,
          colCount: siblings.length,
          session: s,
          updatedAt: s.updatedAt,
        });
      }

      // 根卡到初始状态卡的引导连线
      edges.push({
        id: `${s.id}:entry`,
        sessionId: s.id,
        fromId: s.id,
        toId: `${s.id}:sm:${sm.initial}`,
        event: '',
        kind: 'entry',
        active: !['done', 'failed', 'cancelled'].includes(s.status),
        traversed: true,
        backEdge: false,
      });

      // History must never participate in layout ranks or become a legal exit.
      // Keep the latest observed return after work moves forward again.
      const kinds = new Map(sm.states.map(st => [st.id, st.kind]));
      const returns = (sm.history || []).filter(h => rank.has(h.from) && rank.has(h.to) &&
        ((rank.get(h.from) ?? 0) > (rank.get(h.to) ?? 0) || h.from === h.to));
      const last = returns.at(-1);
      const matches = (/** @type {StateTransitionLog} */ h) => last && h.from === last.from && h.to === last.to &&
        (sm.source === 'derived' || last.event === h.event);
      const observed = last && {
        reason: ['terminal','error'].includes(kinds.get(last.from) || '') ? 'reopen' : 'return',
        count: returns.filter(matches).length, at: last.at,
      };
      let covered = false;
      for (const [idx, tr] of (sm.transitions || []).entries()) {
        const fromRank = rank.get(tr.from) || 0;
        const toRank = rank.get(tr.to) || 0;
        const backEdge = toRank <= fromRank;
        const edgeKey = `${tr.from}->${tr.to}:${tr.event}`;
        const active = sm.current === tr.from && s.status === 'running';
        const recent = analysis.lastEdgeKey === edgeKey;
        const traversed = analysis.traversedEdges.has(`${tr.from}->${tr.to}`);
        const taken = !covered && last && last.from === tr.from && last.to === tr.to &&
          (last.event === tr.event || sm.source === 'derived');
        if (taken) covered = true;
        edges.push({
          id: `${s.id}:tr:${tr.id || idx}`,
          sessionId: s.id,
          fromId: `${s.id}:sm:${tr.from}`,
          toId: `${s.id}:sm:${tr.to}`,
          event: tr.event,
          guard: tr.guard || '',
          kind: 'transition',
          active,
          recent,
          traversed,
          backEdge,
          selfLoop: tr.from === tr.to,
          observed: taken ? observed : undefined,
        });
      }
      if (last && !covered) {
        edges.push({
          id: `${s.id}:return`, kind:'history', sessionId:s.id,
          fromId:`${s.id}:sm:${last.from}`, toId:`${s.id}:sm:${last.to}`,
          event:'', active:false, traversed:true, backEdge:true,
          selfLoop:last.from === last.to, observed,
        });
      }
    }

    return { nodes, edges };
  }

  /**
   * 为状态机节点和会话卡计算无重叠的世界坐标布局。
   * 每个根会话及其状态机图占用独立的横向泳道（或竖向泳道），同一列多分支垂直居中对齐。
   * @param {any[]} nodes
   * @param {'horizontal'|'vertical'} direction
   * @param {Map<string, { w: number, h: number }>} [sizes]
   * @returns {Map<string, { x: number, y: number }>}
   */
  function layoutStateMachineGraph(nodes, direction = 'horizontal', sizes = new Map()) {
    /** @type {Map<string, { x: number, y: number }>} */
    const pos = new Map();
    const roots = nodes.filter(n => n.nodeType === 'session');
    const byOwner = new Map();
    for (const n of nodes) {
      if (n.nodeType !== 'state') continue;
      if (!byOwner.has(n.ownerId)) byOwner.set(n.ownerId, []);
      byOwner.get(n.ownerId).push(n);
    }

    const sizeOf = n => {
      const measured = sizes.get(n.id);
      if (measured && Number.isFinite(measured.w) && Number.isFinite(measured.h) && measured.w > 0 && measured.h > 0) {
        return measured;
      }
      return n.nodeType === 'session' ? { w: SM_ROOT_W, h: SM_ROOT_H } : { w: SM_NODE_W, h: SM_NODE_H };
    };

    let laneOffset = 0;
    for (const root of roots) {
      const states = byOwner.get(root.id) || [];
      const rootSize = sizeOf(root);
      // Group states by rank column
      /** @type {Map<number, any[]>} */
      const cols = new Map();
      let maxCol = 0;
      for (const st of states) {
        const c = st.col || 0;
        if (!cols.has(c)) cols.set(c, []);
        cols.get(c)?.push(st);
        if (c > maxCol) maxCol = c;
      }

      if (direction === 'vertical') {
        // 竖向泳道：从上到下按 rank 排列，同层多状态横向排开
        let maxRowWidth = rootSize.w;
        const rowHeights = new Map();
        const rowWidths = new Map();
        for (const [c, list] of cols) {
          let w = 0;
          let h = 0;
          for (const st of list) {
            const sz = sizeOf(st);
            w += sz.w;
            h = Math.max(h, sz.h);
          }
          w += Math.max(0, list.length - 1) * SM_GAP_Y;
          rowWidths.set(c, w);
          rowHeights.set(c, h);
          maxRowWidth = Math.max(maxRowWidth, w);
        }
        const centerX = laneOffset + maxRowWidth / 2;
        pos.set(root.id, { x: Math.round(centerX - rootSize.w / 2), y: 0 });
        let curY = rootSize.h + SM_GAP_X;
        for (let c = 0; c <= maxCol; c++) {
          const list = cols.get(c);
          if (!list || !list.length) continue;
          const rw = rowWidths.get(c) || 0;
          let curX = centerX - rw / 2;
          for (const st of list) {
            const sz = sizeOf(st);
            pos.set(st.id, { x: Math.round(curX), y: Math.round(curY) });
            curX += sz.w + SM_GAP_Y;
          }
          curY += (rowHeights.get(c) || SM_NODE_H) + SM_GAP_X;
        }
        laneOffset += maxRowWidth + SM_LANE_GAP;
      } else {
        // 横向泳道：左为会话卡，向右依次展开状态机 rank 列，同列多状态垂直居中
        let maxLaneHeight = rootSize.h;
        const colWidths = new Map();
        const colHeights = new Map();
        for (const [c, list] of cols) {
          let w = 0;
          let h = 0;
          for (const st of list) {
            const sz = sizeOf(st);
            w = Math.max(w, sz.w);
            h += sz.h;
          }
          h += Math.max(0, list.length - 1) * SM_GAP_Y;
          colWidths.set(c, w);
          colHeights.set(c, h);
          maxLaneHeight = Math.max(maxLaneHeight, h);
        }
        // 为回边弧线留出顶部安全余量
        const laneTop = laneOffset + 26;
        const centerY = laneTop + maxLaneHeight / 2;
        pos.set(root.id, { x: 0, y: Math.round(centerY - rootSize.h / 2) });
        let curX = rootSize.w + SM_GAP_X;
        for (let c = 0; c <= maxCol; c++) {
          const list = cols.get(c);
          if (!list || !list.length) continue;
          const ch = colHeights.get(c) || 0;
          let curY = centerY - ch / 2;
          for (const st of list) {
            const sz = sizeOf(st);
            pos.set(st.id, { x: Math.round(curX), y: Math.round(curY) });
            curY += sz.h + SM_GAP_Y;
          }
          curX += (colWidths.get(c) || SM_NODE_W) + SM_GAP_X;
        }
        laneOffset = laneTop + maxLaneHeight + SM_LANE_GAP;
      }
    }
    return pos;
  }

  /**
   * 计算两张状态卡片之间的 SVG 贝塞尔路径与标签坐标（支持自环与回边高架弧线，避免穿过节点矩形）。
   * @param {{ x: number, y: number, w: number, h: number }} a
   * @param {{ x: number, y: number, w: number, h: number }} b
   * @param {{ backEdge?: boolean, selfLoop?: boolean, direction?: 'horizontal'|'vertical' }} [opts]
   * @returns {{ d: string, lx: number, ly: number }}
   */
  function stateEdgeGeometry(a, b, opts = {}) {
    if (opts.selfLoop || a === b) {
      const cx = a.x + a.w / 2;
      const top = a.y;
      const d = `M${cx - 22} ${top} C${cx - 26} ${top - 48},${cx + 26} ${top - 48},${cx + 22} ${top}`;
      return { d, lx: cx, ly: top - 40 };
    }
    if (opts.backEdge) {
      // Adjacent states sharing a column connect across the gap, never through a card.
      if (opts.direction !== 'vertical' && a.x === b.x && a.y !== b.y) {
        const x = a.x + Math.min(a.w, b.w) / 2;
        const y1 = a.y < b.y ? a.y + a.h : a.y;
        const y2 = a.y < b.y ? b.y : b.y + b.h;
        return { d: `M${x} ${y1} L${x} ${y2}`, lx: x, ly: (y1 + y2) / 2 };
      }
      // 回边统一走节点上方弧线，避免穿过前向状态卡
      const x1 = a.x + a.w * 0.5;
      const y1 = a.y;
      const x2 = b.x + b.w * 0.5;
      const y2 = b.y;
      const span = Math.max(46, Math.min(110, Math.abs(x1 - x2) * 0.24));
      const peakY = Math.min(y1, y2) - span;
      const d = `M${x1} ${y1} C${x1} ${peakY},${x2} ${peakY},${x2} ${y2}`;
      return { d, lx: (x1 + x2) / 2, ly: peakY + 8 };
    }
    if (opts.direction === 'vertical') {
      const x1 = a.x + a.w / 2;
      const y1 = a.y + a.h;
      const x2 = b.x + b.w / 2;
      const y2 = b.y;
      const dy = Math.max(28, Math.abs(y2 - y1) * 0.48);
      const d = `M${x1} ${y1} C${x1} ${y1 + dy},${x2} ${y2 - dy},${x2} ${y2}`;
      return { d, lx: (x1 + x2) / 2, ly: (y1 + y2) / 2 };
    }
    const x1 = a.x + a.w;
    const y1 = a.y + a.h / 2;
    const x2 = b.x;
    const y2 = b.y + b.h / 2;
    const dx = Math.max(28, Math.abs(x2 - x1) * 0.48);
    const d = `M${x1} ${y1} C${x1 + dx} ${y1},${x2 - dx} ${y2},${x2} ${y2}`;
    return { d, lx: (x1 + x2) / 2, ly: (y1 + y2) / 2 };
  }

  return {
    SM_NODE_W,
    SM_NODE_H,
    SM_ROOT_W,
    SM_ROOT_H,
    inspectStateMachine,
    ensureSessionStateMachine,
    analyzeStateMachine,
    buildCanvasStateMachines,
    layoutStateMachineGraph,
    stateEdgeGeometry,
  };
});
