#!/usr/bin/env node
// tools/shipyard/build.mjs: build the shipyard dashboard, the page that shows this project as a
// spaceship under construction. Two phases, because they have different inputs and different costs.
//
//   node tools/shipyard/build.mjs                read the checked-in parts list plus every GitHub
//                                                issue, and rewrite docs/shipyard/index.html.
//   node tools/shipyard/build.mjs --snapshot     re-derive tools/shipyard/parts.json from the
//                                                floorplan map. Only needed after a floorplan refresh.
//   node tools/shipyard/build.mjs --print        print the page data as JSON, leave the page alone.
//   node tools/shipyard/build.mjs --issues f.json  read issues from a saved `gh issue list --json ...`
//
// Why the split: floorplan/ is generated and git-ignored, so a fresh clone and CI have no graph.json.
// The parts list it produces is small, stable and worth reviewing in a diff, so it is checked in.
// The page then needs nothing but that file and `gh`.
import fs from 'node:fs';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
const root = path.resolve(here, '..', '..');
const pageFile = path.join(root, 'docs', 'shipyard', 'index.html');
const partsFile = path.join(here, 'parts.json');
const graphFile = path.join(root, 'floorplan', 'graph.json');
const baselineFile = path.join(root, 'quality', 'baseline.json');

const argv = process.argv.slice(2);
const opt = (name) => {
  const i = argv.indexOf('--' + name);
  return i < 0 ? null : argv[i + 1] ?? null;
};
const has = (name) => argv.includes('--' + name);

const DATA_START = '<!-- SHIPYARD:DATA:START -->';
const DATA_END = '<!-- SHIPYARD:DATA:END -->';
const readJson = (f) => JSON.parse(fs.readFileSync(f, 'utf8').replace(/^\uFEFF/, ''));

// ── phase 1: floorplan map → parts list ──────────────────────────────────────────────────────────
// A part's criticality is a guess at "how much does breaking this hurt". Three things push it up:
// how many other parts' files import it, how big it is, and how thin its tests are. The weights are
// a judgement call, kept here in one place so they can be argued with.

const KIND_WEIGHT = {
  service: 1, data: 0.9, library: 0.75, feature: 0.6, ui: 0.6,
  script: 0.45, test: 0.5, infra: 0.5, external: 0.55,
};

function snapshot() {
  if (!fs.existsSync(graphFile)) {
    console.error('✗ No floorplan/graph.json. A floorplan refresh has to run first; nothing else produces the map.');
    process.exit(1);
  }
  const graph = readJson(graphFile);
  const nodes = graph.nodes || [];
  const files = graph.files || [];
  const links = graph.links || [];

  const coverage = (() => {
    try {
      const base = readJson(baselineFile);
      return Object.entries(base.metrics || {})
        .filter(([k]) => k.startsWith('coverage/'))
        .map(([k, v]) => [k.slice('coverage/'.length), v]);
    } catch {
      return [];
    }
  })();

  const children = new Map();
  for (const n of nodes) {
    if (!n.parent) continue;
    if (!children.has(n.parent)) children.set(n.parent, []);
    children.get(n.parent).push(n.id);
  }
  const subtree = (id) => {
    const out = new Set([id]);
    const walk = (cur) => {
      for (const kid of children.get(cur) || []) {
        if (out.has(kid)) continue;
        out.add(kid);
        walk(kid);
      }
    };
    walk(id);
    return out;
  };

  const filesOf = new Map();
  for (const f of files) {
    if (!filesOf.has(f.n)) filesOf.set(f.n, []);
    filesOf.get(f.n).push(f);
  }
  const nodeOfFile = new Map(files.map((f) => [f.p, f.n]));

  const measures = new Map();
  for (const n of nodes) {
    const sub = subtree(n.id);
    let loc = 0;
    let count = 0;
    for (const id of sub) {
      for (const f of filesOf.get(id) || []) {
        loc += f.loc || 0;
        count += 1;
      }
    }
    let inbound = 0;
    for (const l of links) {
      const a = nodeOfFile.get(String(l.a).replace(/^f:/, ''));
      const b = nodeOfFile.get(String(l.b).replace(/^f:/, ''));
      if (!a || !b || a === b) continue;
      if (sub.has(b) && !sub.has(a)) inbound += 1;
    }
    const cover = coverage
      .filter(([pkg]) => (n.paths || []).some((p) => pkg === String(p).replace(/\/\*\*$/, '').replace(/\/\*\*\/.*$/, '')))
      .map(([, v]) => v);
    measures.set(n.id, {
      files: count,
      loc,
      dependents: inbound,
      coverage: cover.length ? Math.round((cover.reduce((s, v) => s + v, 0) / cover.length) * 100) / 100 : null,
    });
  }

  const read = (n) => {
    const m = measures.get(n.id) || { files: 0, loc: 0, dependents: 0, coverage: null };
    if (n.kind === 'external') return { ...m, score: 0.55, crit: 'external' };
    const inNorm = Math.min(1, m.dependents / 12);
    const locNorm = Math.min(1, Math.log10(m.loc + 1) / Math.log10(12000));
    const kindW = KIND_WEIGHT[n.kind] ?? 0.5;
    let score = 0.45 * inNorm + 0.3 * locNorm + 0.25 * kindW;
    // Thin tests make a part urgent even when little depends on it: you cannot change it safely.
    if (m.coverage !== null && m.coverage < 80) score += ((80 - m.coverage) / 80) * 0.15;
    score = Math.max(0, Math.min(1, score));
    const crit = score >= 0.8 ? 'critical' : score >= 0.6 ? 'high' : score >= 0.42 ? 'medium' : 'low';
    return { ...m, score: Math.round(score * 1000) / 1000, crit };
  };

  const repo = graph.meta?.repos?.[0]?.remote || '';
  const out = {
    schema: 'shipyard/parts@1',
    generatedAt: new Date().toISOString(),
    project: graph.project?.name || '',
    summary: graph.project?.summary || '',
    repo: repo.replace(/^.*github\.com[:/]/, '').replace(/\.git$/, ''),
    branch: graph.meta?.repos?.[0]?.branch || '',
    parts: nodes
      .map((n) => ({
        id: n.id,
        label: n.label,
        kind: n.kind,
        summary: n.summary || '',
        ...read(n),
      }))
      .sort((a, b) => b.score - a.score),
  };
  fs.writeFileSync(partsFile, JSON.stringify(out, null, 1) + '\n');
  console.log(`✓ ${path.relative(root, partsFile)}: ${out.parts.length} parts from the floorplan map`);
  if (!fs.existsSync(path.join(root, 'floorplan', 'graph.json'))) console.log('  (graph.json will not be in git; this file is what ships with it)');
  return out;
}

if (has('snapshot')) {
  const snap = snapshot();
  console.log(`  ${snap.parts.filter((p) => p.crit === 'critical').length} critical · ${snap.parts.filter((p) => p.crit === 'high').length} high`);
  process.exit(0);
}

// ── phase 2: parts list + issues → the page ─────────────────────────────────────────────────────
// An issue label names the shipyard system it belongs to. Narrower areas come before broader ones.

const AREA_TO_PART = [
  ['area:portal', 'platform-app.shell'],
  ['area:appd', 'platform-app'],
  ['area:hostd', 'host-app'],
  ['area:deploy', 'deployment'],
  ['area:ci', 'quality-tools'],
  ['area:observability', 'runner'],
  ['type:security', 'platform-app.signin'],
  ['type:docs', 'platform-app.shell'],
  ['accessibility', 'platform-app.shell'],
];

// A part with no area label falls back to the part its kind best describes: the work is somewhere
// in the project, so it loads the structural spine rather than an arbitrary pod.
const KIND_FALLBACK = {
  service: 'platform-app',
  data: 'platform-app.data',
  ui: 'platform-app.shell',
  library: 'agent',
  script: 'quality-tools',
  test: 'tests',
  infra: 'deployment',
  external: 'assetto-server',
};

if (!fs.existsSync(partsFile)) {
  console.error(`✗ No ${path.relative(root, partsFile)}. Run: node tools/shipyard/build.mjs --snapshot`);
  process.exit(1);
}
const inv = readJson(partsFile);

let issues;
const issuesArg = opt('issues');
if (issuesArg) {
  issues = readJson(path.resolve(issuesArg));
} else {
  const args = ['issue', 'list', '--state', 'all', '--limit', '400',
    '--json', 'number,title,state,labels,milestone,createdAt,updatedAt,url'];
  if (inv.repo) args.push('--repo', inv.repo);
  try {
    issues = JSON.parse(execFileSync('gh', args, { encoding: 'utf8', maxBuffer: 32 * 1024 * 1024 }));
  } catch (e) {
    console.error('✗ Could not read issues from `gh`: ' + String(e.message).split('\n')[0]);
    console.error('  Run `gh auth login`, or pass a saved list with --issues <file>.');
    process.exit(1);
  }
}

const now = new Date();
const RECENT = 7 * 24 * 3600 * 1000;

const partFor = (issue) => {
  const names = (issue.labels || []).map((l) => l.name);
  for (const [label, part] of AREA_TO_PART) if (names.includes(label)) return part;
  const kind = names.includes('type:infra') ? 'infra'
    : names.includes('type:security') ? 'ui'
    : names.includes('documentation') ? 'ui'
    : names.includes('type:feature') ? 'feature'
    : 'feature';
  return KIND_FALLBACK[kind] || 'platform-app';
};

const parts = new Map();
for (const p of inv.parts || []) {
  parts.set(p.id, { ...p, issues: [], open: 0, closed: 0 });
}

let openTotal = 0;
let closedTotal = 0;
const stages = new Map();

for (const issue of issues) {
  const target = partFor(issue);
  const part = parts.get(target);
  const open = issue.state === 'OPEN';
  if (open) openTotal += 1; else closedTotal += 1;
  const created = Date.parse(issue.createdAt || '');
  const recent = Number.isFinite(created) && now - created < RECENT;
  if (part) {
    if (open) part.open += 1; else part.closed += 1;
    part.issues.push({
      number: issue.number,
      title: issue.title,
      url: issue.url || '',
      open,
      recent,
      labels: (issue.labels || []).map((l) => l.name),
    });
  }
  const ms = issue.milestone?.title;
  if (ms) {
    if (!stages.has(ms)) stages.set(ms, { title: ms, open: 0, closed: 0, parts: new Set() });
    const stage = stages.get(ms);
    if (open) stage.open += 1; else stage.closed += 1;
    if (part) stage.parts.add(target);
  }
}

const list = [...parts.values()]
  .map((p) => ({ ...p, issues: p.issues.sort((a, b) => Number(b.open) - Number(a.open) || b.number - a.number) }))
  .sort((a, b) => b.score - a.score);

const load = list.reduce((s, p) => s + p.score, 0);
const intact = list.reduce((s, p) => s + (p.open === 0 ? p.score : p.open === 1 ? p.score * 0.45 : 0), 0);
const criticalOpen = list.filter((p) => p.crit === 'critical' && p.open > 0).length;

const data = {
  schema: 'shipyard/1',
  generatedAt: now.toISOString(),
  project: { name: inv.project || 'this project', summary: inv.summary || '' },
  repo: inv.repo || '',
  branch: inv.branch || '',
  counts: { open: openTotal, closed: closedTotal, issues: openTotal + closedTotal },
  readiness: load ? Math.round((intact / load) * 1000) / 1000 : 0,
  criticalOpen,
  launchReady: openTotal === 0,
  stages: [...stages.values()]
    .map((s) => ({
      title: s.title,
      open: s.open,
      closed: s.closed,
      done: Math.round((s.closed / Math.max(1, s.closed + s.open)) * 1000) / 1000,
      parts: [...s.parts],
    }))
    .sort((a, b) => a.title.localeCompare(b.title)),
  parts: list,
};

if (has('print')) {
  process.stdout.write(JSON.stringify(data, null, 2) + '\n');
  process.exit(0);
}

if (!fs.existsSync(pageFile)) {
  console.error(`✗ No page at ${path.relative(root, pageFile)}. It is written by hand; this script only fills in its data block.`);
  process.exit(1);
}

const html = fs.readFileSync(pageFile, 'utf8');
const start = html.indexOf(DATA_START);
const end = html.indexOf(DATA_END);
if (start < 0 || end < 0 || end < start) {
  console.error(`✗ ${path.relative(root, pageFile)} has no ${DATA_START} … ${DATA_END} block to fill.`);
  process.exit(1);
}
// Keep the snapshot byte-identical when nothing but the clock moved. The scheduled workflow decides
// whether to open a pull request by asking `git diff` if anything changed, so a timestamp that ticks
// on every run would make it open one every day, forever.
const canonical = (v) => JSON.stringify(v, (k, val) =>
  val && typeof val === 'object' && !Array.isArray(val)
    ? Object.fromEntries(Object.entries(val).sort(([a], [b]) => a.localeCompare(b)))
    : val);
const withoutClock = (v) => canonical({ ...v, generatedAt: null });

const previous = (() => {
  try {
    const inner = html.slice(start, end);
    const m = inner.match(/<script[^>]*>([\s\S]*?)<\/script>/);
    return m ? JSON.parse(m[1]) : null;
  } catch {
    return null;
  }
})();
if (previous && withoutClock(previous) === withoutClock(data)) data.generatedAt = previous.generatedAt;

const json = JSON.stringify(data, null, 1).replace(/</g, '\\u003c');
const block = `${DATA_START}\n<script id="shipyard-data" type="application/json">${json}</script>\n${DATA_END}`;
const next = html.slice(0, start) + block + html.slice(end + DATA_END.length);

if (next === html) {
  console.log(`✓ ${path.relative(root, pageFile)} already up to date`);
} else {
  fs.writeFileSync(pageFile, next);
  console.log(`✓ Shipyard data written into ${path.relative(root, pageFile)} (${(Buffer.byteLength(next) / 1024).toFixed(0)} KB)`);
}
console.log(`  ${data.counts.open} open / ${data.counts.closed} closed issues · readiness ${(data.readiness * 100).toFixed(0)}% · ${list.length} parts`);
if (criticalOpen) console.log(`  ⚠ ${criticalOpen} critical part(s) have open work`);
