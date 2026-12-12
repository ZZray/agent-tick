#!/usr/bin/env node
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { execFileSync } from 'node:child_process';
import assert from 'node:assert/strict';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const read = rel => fs.readFileSync(path.join(root, rel), 'utf8');

const indexHtml = read('web/index.html');
const mcpGo = read('mcp.go');
const apiGo = read('api.go');
const protoMd = read('AGENT_PROTOCOL.md');
const skillMd = read('skill/SKILL.md');

// 1. JS syntax check for standalone module & extracted inline script
execFileSync(process.execPath, ['--check', path.join(root, 'web/state-machine.js')]);
const scripts = indexHtml.match(/<script>([\s\S]*?)<\/script>/g) || [];
assert.ok(scripts.length >= 1, 'web/index.html must contain inline script');
const tmpJs = path.join(os.tmpdir(), 'agent_tick_contract_inline_' + process.pid + '.js');
fs.writeFileSync(tmpJs, scripts[scripts.length - 1].slice(8, -9));
try {
  execFileSync(process.execPath, ['--check', tmpJs]);
} finally {
  fs.rmSync(tmpJs, { force: true });
}

// 2. Ensure zero side-rail / module-card regressions remain in web/index.html
assert.doesNotMatch(indexHtml, /\b(scr-side|cv-rail|cvModuleCard|cvRailTask|cvSetRailPeek)\b/, 'big screen must keep zero side occupation and state-machine projection');

// 3. Cross-check MCP tool names between mcp.go, AGENT_PROTOCOL.md, and skill/SKILL.md
const toolNames = [...new Set([...mcpGo.matchAll(/"name":\s*"(tick_[a-z_]+)"/g)].map(m => m[1]))];
assert.ok(toolNames.length >= 8, 'expected >= 8 MCP tools in mcp.go');
const instrBlock = mcpGo.match(/const mcpInstructions = `([\s\S]*?)`/)?.[1] || '';
for (const name of toolNames) {
  assert.ok(protoMd.includes(name), `AGENT_PROTOCOL.md missing MCP tool ${name}`);
  assert.ok(skillMd.includes(name) || skillMd.includes(name.replace('_', ' ')), `skill/SKILL.md missing ${name}`);
  assert.ok(instrBlock.includes(name) || name === 'tick_show', `mcpInstructions missing ${name}`);
}

// 4. Cross-check state-machine & callback/archive endpoints in api.go and AGENT_PROTOCOL.md
for (const endpoint of ['/api/sessions/{id}/transition', '/api/callbacks', '/api/archive/policy', '/api/diagnostics']) {
  assert.ok(apiGo.includes(endpoint), `api.go missing ${endpoint}`);
}
for (const docEndpoint of ['/api/sessions/:id/transition', '/api/callbacks', '/api/archive/policy', '/api/diagnostics']) {
  assert.ok(protoMd.includes(docEndpoint), `AGENT_PROTOCOL.md missing ${docEndpoint}`);
}

console.log(`check_contracts OK (${toolNames.length} MCP tools synced, JS syntax valid, 0 screen regressions).`);
