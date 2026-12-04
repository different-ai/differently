import assert from 'node:assert/strict';
import test from 'node:test';
import { poolMetrics } from '../../internal/dashboard/static/summary.js';
import { navigationGroups } from '../../internal/dashboard/static/navigation.js';

const metric = (pools, label) => poolMetrics(pools).find(m => m.label === label);
const links = (local, scopes) => navigationGroups(local, scopes).flatMap(g => g.items.map(i => i.href));

test('pool totals distinguish missing slot readings, mixed limits and unknown regions', () => {
  const pools = [
    { trust: 'private', region: 'eu', health: 'healthy', active: 0, maxConcurrency: 4 },
    { trust: 'external', region: 'eu', health: 'unavailable', active: 2, maxConcurrency: 6 },
  ];
  assert.equal(metric(pools, 'Occupied slots').value, '2');
  assert.match(metric(pools, 'Occupied slots').detail, /10 configured slots/);
  assert.equal(metric(pools, 'Reported regions').value, '1');
  assert.match(metric(pools, 'Healthy pools').detail, /1 unavailable/);
  delete pools[1].maxConcurrency;
  assert.doesNotMatch(metric(pools, 'Occupied slots').detail, /configured slots/);
  delete pools[1].active;
  assert.equal(metric(pools, 'Occupied slots').value, '—');
  assert.equal(metric([{ health: 'unknown' }], 'Reported regions').value, '—');
});

test('the local menu keeps setup available offline and shows the destinations the key can read', () => {
  const offline = links(true, []);
  assert.deepEqual(offline.sort(), ['/#cloud', '/#cloud-secrets', '/#installation', '/#launch', '/#machine', '/#setup-file', '/#stacks', '/#start', '/#summary', '/demos.html', '/environment.html', '/install.html']);
  assert.ok(links(true, ['admin']).includes('/#launch'));
  assert.ok(!links(false, ['admin']).includes('#launch'));
  assert.ok(!links(true, ['sandboxes:read']).includes('/#launch'));
  const reader = links(true, ['usage:read', 'audit:read']);
  assert.ok(reader.includes('/dashboard/#usage') && reader.includes('/dashboard/#audit'));
  assert.ok(!reader.includes('/dashboard/#pools') && !reader.includes('/dashboard/#keys'));
  assert.ok(links(true, ['org:admin']).includes('/dashboard/#keys'));
  assert.ok(!links(true, ['org:admin']).includes('/dashboard/#organizations'));
  assert.ok(links(true, ['admin']).includes('/dashboard/#trust'));
  assert.ok(links(false, ['admin']).includes('#pools'));
  assert.ok(!links(false, ['admin']).includes('/#machine'));
  assert.ok(!links(false, ['admin']).some(href => href.endsWith('.html')));
});

test('the slot meter covers only pools reporting both occupancy and a configured limit', () => {
  const bounded = { active: 4, maxConcurrency: 4 };
  const mixed = metric([bounded, { active: 2 }, { maxConcurrency: 8 }], 'Occupied slots');
  assert.deepEqual(mixed.meter, { occupied: 4, limit: 4, pools: 1 });
  assert.match(mixed.detail, /4 of 4.*1 of 3 pools/);
  assert.equal(metric([{ active: 2 }], 'Occupied slots').meter, undefined);
});

test('running resources and estimates preserve currency, scope and missing readings', async () => {
  const { runningMetrics, formatEstimate } = await import('../../internal/dashboard/static/usage.js');
  const row = (running, currency, hourlyEstimate) => ({ costCurrency: currency, poolDetails: {
    running, resources: { cpu: running, memoryMiB: running * 512, diskGiB: running * 2 }, hourlyEstimate,
  } });
  const metrics = runningMetrics({ lines: [row(2, 'EUR', .4), row(1, 'USD', .2), row(1, undefined, 0)] });
  assert.equal(metrics[0].value, '4');
  assert.match(metrics[0].detail, /4 vCPU · 2 GiB RAM/);
  assert.equal(metrics[1].value, 'Partial');
  assert.equal(runningMetrics({ lines: [row(2, 'EUR', .4), row(1, 'USD', .2)] })[1].value, 'Mixed currencies');
  assert.equal(runningMetrics({ lines: [row(2, 'EUR', .4), row(1, 'EUR', .2)] })[1].value, 'EUR 0.60');
  assert.match(metrics[1].detail, /3 of 4 running sandboxes priced/);
  assert.equal(runningMetrics({ lines: [{}] })[0].value, '—');
  assert.equal(runningMetrics({ lines: null, total: { sandboxes: 0 } })[0].value, '0');
  assert.equal(formatEstimate({estimatedCost: 0}), 'Unknown');
  assert.equal(formatEstimate({estimatedCost: 0, costCurrency: 'USD'}), 'USD 0.00');
  assert.equal(formatEstimate({estimatedCost: 0.005, costCurrency: 'USD'}), 'USD 0.01');
  assert.equal(formatEstimate({estimatedCost: .00001, costCurrency: 'CHF'}), '< CHF 0.01');
});

test('recent change compares two observed readings from the same installation and key', async () => {
  const { observedLoad, recentChange } = await import('../../internal/dashboard/static/summary.js');
  const read = (active, running, at, extra = {}) => observedLoad({
    reachable: true, installation: 'i1', keyId: 'k1', pools: [{pool: 'a', active}],
    usage: {lines: [{poolDetails: {running}}]}, ...extra,
  }, at);
  const first = read(1, 0, 1000), second = read(2, 1, 65000);
  assert.equal(recentChange(null, second), undefined);
  assert.deepEqual(recentChange(first, second), {from: 1000, to: 65000, rows: [
    ['Occupied slots', '1 → 2 (+1)'], ['Running sandboxes', '0 → 1 (+1)'],
  ]});
  assert.equal(recentChange(first, read(2, 1, 70000, {keyId: 'k2'})), undefined);
  const partial = read(undefined, 0, 90000, {poolProblem: 'Failed to read inventory'});
  assert.deepEqual(recentChange(second, partial).rows, [['Running sandboxes', '1 → 0 (−1)']]);
});
