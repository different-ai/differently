import assert from 'node:assert/strict';
import { test } from 'node:test';
import { askOpenWorkHref } from '../../internal/dashboard/static/ask-openwork.js';
import { navigationGroups } from '../../internal/dashboard/static/navigation.js';
import { nav, footerNav } from '../src/lib/nav.ts';

test('every console destination opens an editable question about that screen in OpenWork', () => {
  const embedded = navigationGroups(true, ['admin']).flatMap(group => group.items.map(item => item.title));
  const hosted = [...nav.flatMap(group => group.items), ...footerNav].filter(item => item.id !== 'docs').map(item => item.label);
  const screens = new Set([...embedded, ...hosted, 'Sign in', 'Connect', 'Dashboard sign in', 'Review installation', 'Deployment ready']);
  const prompts = new Set();
  for (const screen of screens) {
    const link = new URL(askOpenWorkHref(screen));
    assert.equal(link.protocol, 'openwork:');
    assert.equal(link.host, 'chat');
    assert.deepEqual([...link.searchParams.keys()], ['prompt']);
    const question = link.searchParams.get('prompt');
    assert.ok(question.includes(screen), screen);
    assert.match(question, /Differently/);
    assert.ok(question.endsWith('?'), screen);
    prompts.add(question);
  }
  assert.equal(prompts.size, screens.size);
});

test('an unknown view uses a fixed general question', () => {
  for (const view of ['x?token=local-secret', '__proto__', 'constructor', undefined]) {
    const prompt = new URL(askOpenWorkHref(view)).searchParams.get('prompt');
    assert.equal(prompt, 'How do I get started with the Differently console?');
  }
});

const promptFor = (screen, doc) => new URL(askOpenWorkHref(screen, doc)).searchParams.get('prompt');

test('Summary includes only the displayed counts and scopes a partial capacity bar', () => {
  const readings = [
    ['Healthy pools', '2 / 3'], ['Occupied slots', '8'], ['Running sandboxes', '—'],
    ['Provider credential', 'hidden-name'], ['Healthy pools', 'https://server.example/?session=hidden-name'],
  ];
  const doc = {
    querySelectorAll: () => readings.map(([label, value]) => ({
      querySelector: selector => ({ textContent: selector === 'dt' ? label : value }),
    })),
    querySelector: () => ({ getAttribute: () => '2 of 6 configured slots occupied' }),
  };
  const prompt = promptFor('Summary', doc);
  assert.match(prompt, /Visible to the current key:\nHealthy pools: 2 \/ 3\nOccupied slots: 8\nRunning sandboxes: unavailable/);
  assert.match(prompt, /Pools reporting limits: 2 of 6 configured slots occupied/);
  assert.doesNotMatch(prompt, /credential|hidden-name|https:/);
});

test('Usage carries approved filters and does not copy other form values', () => {
  let group = 'project';
  const doc = { querySelector: () => ({ querySelector: name => ({ value: name.includes('period') ? '168' : group }) }) };
  assert.match(promptFor('Usage', doc), /Records overlapping the last 168 hours\nGrouped by project/);
  group = 'secret-project';
  assert.doesNotMatch(promptFor('Usage', doc), /Grouped by|secret-project/);
});

test('the install wizard picks its visible stage without copying a plan or connection string', () => {
  let ready = false;
  const doc = {
    querySelector: id => id === '#connection-ready' ? { hidden: !ready } : id === '#review-card' ? { hidden: false } : null,
    querySelectorAll: () => [],
  };
  assert.match(promptFor('Set up providers', doc), /Review installation screen/);
  ready = true;
  assert.match(promptFor('Set up providers', doc), /Deployment ready screen/);
});
