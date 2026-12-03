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
  assert.deepEqual(offline.sort(), ['/#cloud', '/#cloud-secrets', '/#installation', '/#launch', '/#machine', '/#setup-file', '/#stacks', '/#summary', '/demos.html', '/install.html']);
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
