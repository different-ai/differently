import assert from 'node:assert/strict';
import test from 'node:test';
import { registerScreenTools, screenReadings, statusReading, usageReading } from '../../internal/dashboard/static/webmcp.js';

// A document can keep its hidden Summary mounted while the user navigates.
function dashboard() {
  const tools = new Map();
  const summary = {}, usage = {};
  const active = {dataset: {page: 'summary'}, textContent: 'Summary', getClientRects: () => [1], closest: () => null};
  const nodes = new Map([
    ['[aria-current="page"][data-page]', active],
    ['.ds-results', summary], ['.ds-usage-results', usage],
    ['#login', {hidden: true}], ['#nav', {hidden: false}],
  ]);
  const doc = {
    modelContext: {registerTool(tool) { tools.set(tool.name, tool); }},
    querySelector: selector => nodes.get(selector) ?? null,
    querySelectorAll: () => [active],
  };
  return {doc, tools, active, nodes, summary, usage};
}

test('one registration follows navigation, sign-in, denied routes and pending reads', async () => {
  const {doc, tools, active, nodes, summary, usage} = dashboard();
  await registerScreenTools(doc, 'Dashboard');
  assert.equal(tools.size, 3);
  for (const tool of tools.values()) {
    assert.equal(tool.annotations.readOnlyHint, true);
    assert.deepEqual(tool.inputSchema.properties, {});
  }
  const read = name => tools.get('differently_' + name).execute({});
  assert.equal((await read('current_view')).title, 'Summary');
  assert.equal((await read('status')).state, 'loading');
  screenReadings.set(summary, {state: 'ready', visiblePools: 2});
  assert.equal((await read('status')).visiblePools, 2);
  active.dataset.page = 'usage';
  active.textContent = 'Usage';
  assert.equal((await read('current_view')).title, 'Usage');
  assert.equal((await read('status')).state, 'off_view');
  screenReadings.set(usage, {state: 'unavailable'});
  assert.equal((await read('usage')).state, 'unavailable');
  nodes.delete('[aria-current="page"][data-page]');
  assert.equal((await read('current_view')).state, 'unavailable');
  assert.equal((await read('usage')).state, 'unavailable');
  nodes.get('#login').hidden = false;
  assert.equal((await read('current_view')).state, 'signed_out');
  assert.equal((await read('status')).state, 'signed_out');
});

test('registration tolerates unsupported browsers and rejected registration', async () => {
  await registerScreenTools({}, 'Local console');
  let signal;
  await registerScreenTools({modelContext: {async registerTool(_, options) {
    signal = options.signal;
    throw new Error('Registration disabled');
  }}}, 'Local console');
  assert.ok(signal.aborted);
});

test('status projects pool readings and distinguishes unavailable inventory from an empty installation', () => {
  const secret = 'dly_canary_credential';
  const status = {reachable: true, store: 'ready', url: 'http://localhost/?token=private',
    keyId: secret, pools: [{pool: 'private-eu', health: 'healthy', active: 2, enabled: true, config: {apiKey: secret}}]};
  const reading = statusReading(status, 1000);
  assert.equal(reading.pools[0].name, 'private-eu');
  assert.equal(reading.pools[0].occupiedSlots, 2);
  assert.equal(reading.visiblePools, 1);
  assert.doesNotMatch(JSON.stringify(reading), /dly_|localhost|token|apiKey/);
  assert.equal(statusReading({...status, pools: []}, 1000).visiblePools, 0);
  const denied = statusReading({...status, poolProblem: secret}, 1000);
  assert.equal(denied.visiblePools, undefined);
  assert.equal(denied.state, 'partial');
  assert.doesNotMatch(JSON.stringify(denied), /private-eu|dly_/);
  assert.equal(statusReading({...status, reachable: false}, 1000).state, 'unavailable');
});

test('usage reports the selected window and groups, including zero and unknown prices', () => {
  const line = {key: 'team-a', sandboxes: 2, runSeconds: 7200, cpuSeconds: 3600, memoryGiBSeconds: 1800,
    costCurrency: 'EUR', estimatedCost: 0, token: 'private-token'};
  const report = {groupBy: 'project', lines: [line, {...line, key: 'http://localhost/?token=private'}],
    total: {...line, costCurrency: ''}, note: 'private-token'};
  const reading = usageReading(report, 168, 'project', 1000);
  assert.equal(reading.periodHours, 168);
  assert.equal(reading.groupBy, 'project');
  assert.deepEqual(reading.rows[0], {name: 'team-a', sandboxes: 2, runHours: 2, cpuHours: 1, memoryGiBHours: 0.5, estimatedCost: 0, currency: 'EUR'});
  assert.equal(reading.total.estimatedCost, null);
  assert.doesNotMatch(JSON.stringify(reading), /localhost|token/);
  assert.deepEqual(usageReading({...report, lines: []}, 24, 'trust', 1000).rows, []);
});

test('an old usage request cannot replace the reading for the selected filters', async () => {
  const {mountUsage} = await import('../../internal/dashboard/static/usage.js');
  const group = {value: 'pool', addEventListener(_, handler) { this.change = handler; }};
  const period = {addEventListener() {}};
  const results = {};
  const nodes = {'[name="group"]': group, '[name="period"]': period, '.ds-usage-results': results};
  const root = {classList: {add() {}}, querySelector: selector => nodes[selector]};
  const requests = [];
  const first = mountUsage(root, () => new Promise((resolve, reject) => requests.push({resolve, reject})));
  group.value = 'project';
  const second = group.change();
  assert.deepEqual(screenReadings.get(results), {state: 'loading', periodHours: 720, groupBy: 'project'});
  requests[1].reject(new Error('private URL or credential in upstream error'));
  await second;
  requests[0].resolve({total: {sandboxes: 0}, lines: []});
  await first;
  assert.deepEqual(screenReadings.get(results), {state: 'unavailable', periodHours: 720, groupBy: 'project'});
  const third = group.change();
  requests[2].resolve({total: {sandboxes: 0}, lines: []});
  await third;
  assert.equal(screenReadings.get(results).total.sandboxes, 0);
  assert.equal(screenReadings.get(results).groupBy, 'project');
});

test('a local deep link identifies the visible wizard even when its menu entry is absent', async () => {
  const {doc, tools, nodes} = dashboard();
  nodes.delete('[aria-current="page"][data-page]');
  nodes.set('#place[data-page]', {dataset: {page: 'launch'}, textContent: 'Create sandbox'});
  nodes.set('.launch-steps [aria-current="step"]', {textContent: 'Review'});
  await registerScreenTools(doc, 'Local console');
  const view = await tools.get('differently_current_view').execute({});
  assert.equal(view.title, 'Create sandbox');
  assert.equal(view.step, 'Review');
});

test('screen tools omit links in a closed group or a hidden sidebar', async () => {
  const {doc, tools, active} = dashboard();
  doc.querySelectorAll = () => [
    active,
    {...active, textContent: 'Installation', closest: () => ({open: false})},
    {...active, textContent: 'API keys', getClientRects: () => []},
  ];
  await registerScreenTools(doc, 'Local console');
  const view = await tools.get('differently_current_view').execute({});
  assert.deepEqual(view.navigation, ['Summary']);
});

test('the local tour exposes its visible step until the user leaves the tour', async () => {
  const {doc, tools, active, nodes} = dashboard();
  active.dataset.page = 'start';
  active.textContent = 'Start here';
  await registerScreenTools(doc, 'Local console');
  const read = () => tools.get('differently_current_view').execute({});
  const heading = '#start-tour:not([hidden]) [data-tour-step]:not([hidden]) h1';
  nodes.set(heading, {textContent: 'Deploy when you’re ready'});
  assert.equal((await read()).step, 'Deploy when you’re ready');
  nodes.delete(heading);
  assert.equal((await read()).step, undefined);
});
