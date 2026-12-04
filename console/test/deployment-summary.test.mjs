import assert from 'node:assert/strict';
import test from 'node:test';
import { askOpenWorkHref } from '../../internal/dashboard/static/ask-openwork.js';
import { nav, footerNav } from '../src/lib/nav.ts';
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
  assert.deepEqual(offline.sort(), ['/#cloud', '/#cloud-secrets', '/#installation', '/#machine', '/#projects', '/#setup-file', '/#stacks', '/#summary', '/demos.html', '/environment.html', '/install.html']);
  assert.ok(!links(true, ['admin']).includes('/#launch'));
  assert.ok(!links(false, ['admin']).includes('#launch'));
  assert.ok(!links(true, ['sandboxes:read']).includes('/#launch'));
  assert.ok(navigationGroups(true, ['sandboxes:write'])[0].items.some(i => i.title === 'Projects' && i.href === '/#projects'));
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

test('everyday actions stay visible and settings are grouped by intent', () => {
  const groups = navigationGroups(true, ['admin']);
  assert.deepEqual(groups[0].items.map(i => i.id), ['summary', 'projects']);
  assert.ok(groups.find(g => g.label === 'Settings').items.some(i => i.id === 'installation'));
  assert.ok(groups.find(g => g.label === 'Environments').items.some(i => i.id === 'install'));
  assert.equal(groups.flatMap(g => g.items).filter(i => i.id === 'start').length, 0);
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

test('every console destination opens an editable question about that screen in OpenWork', () => {
  const embedded = navigationGroups(true, ['admin']).flatMap(group => group.items.map(item => item.title));
  const hosted = [...nav.flatMap(group => group.items), ...footerNav].filter(item => !item.href.startsWith('https://')).map(item => item.label);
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

test('Start here drafts a question for the visible tour step and handles skip', () => {
  let title;
  const doc = {querySelector: selector => {
    assert.equal(selector, '#start-tour:not([hidden]) [data-tour-step]:not([hidden]) h1');
    return title && {textContent: title};
  }};
  const steps = [
    ['Your cloud keys never reach us', /without a cloud login/],
    ['Choose your cloud', /switch clouds/],
    ['Inspect the code and the plan', /source code.*Terraform/],
    ['Deploy when you’re ready', /GitHub Actions/],
  ];
  for (const [step, question] of steps) {
    title = step;
    const draft = promptFor('Start here', doc);
    assert.ok(draft.includes('Start here'));
    assert.ok(draft.includes(step));
    assert.match(draft, question);
  }
  title = null;
  const home = promptFor('Start here', doc);
  assert.match(home, /first sandbox/);
  title = 'unrecognized-user-input';
  assert.equal(promptFor('Start here', doc), home);
});

test('Summary offers setup for local development and leads with configured providers', async () => {
  const {resources} = await import('../../internal/dashboard/static/summary.js');
  const base = {reachable:true, operator:true, pools:[]};
  const dev = {pool:'devhost', adapter:'devhost', active:0};
  assert.match(resources({...base, pools:[dev]}, null, true), /No cloud sandbox providers set up.*?Add a provider.*?Local and test runtimes/s);
  const busyLocal = resources({...base, pools:[{...dev,active:1}]}, null, true);
  assert.match(busyLocal, /devhost.*?1 slot occupied.*?Add a provider/s);
  assert.doesNotMatch(busyLocal, /Set up your first/);
  const connected = resources({...base, pools:[dev, {pool:'west',adapter:'daytona',health:'healthy',active:1}]}, null, true);
  assert.match(connected, /west.*?Healthy.*?Add a provider.*?Local and test runtimes/s);
  assert.doesNotMatch(connected, /Set up your first/);
  assert.match(resources({...base, operator:false}, null, true), /visible to this key/);
  assert.doesNotMatch(resources({...base, poolProblem:'No inventory'}, null, true), /Set up your first/);
  assert.doesNotMatch(resources(base, null, false), /local\/provider\/setup/);
});

test('each provider choice opens its setup directly and has a local brand mark', async () => {
  const {resources} = await import('../../internal/dashboard/static/summary.js');
  const html = resources({reachable:true, operator:true, pools:[]}, null, true);
  const choices = [...html.matchAll(/<a\b[^>]*href="\/local\/provider\/setup\?provider=([^"]+)"[^>]*>([\s\S]*?)<\/a>/g)];
  assert.deepEqual(choices.map(([, id]) => id), ['azure', 'gcp', 'aws', 'context', 'opensandbox', 'daytona', 'freestyle']);
  for (const [, id, content] of choices) {
    const mark = id === 'context' ? 'kubernetes' : id;
    assert.ok(content.includes('src="/' + mark + '.png"'));
    assert.match(content, /alt=""/);
    assert.match(content, /<strong>[^<]+<\/strong>/);
  }
  assert.doesNotMatch(html, /<select/);
  const offline = resources({reachable:false, problem:'Server unavailable'}, null, true);
  assert.match(offline, /Server unavailable[\s\S]*class="provider-choice"/);
  assert.doesNotMatch(offline, /No cloud sandbox providers set up/);
});

test('local Summary leads with connections and projects and carries the chosen goal into setup', async () => {
  const {resources} = await import('../../internal/dashboard/static/summary.js');
  const html = resources({reachable:true, operator:true, pools:[]}, null, true);
  assert.match(html, /What would you like to do[\s\S]*Add a provider/);
  assert.match(html, /href="\/#projects"/);
  for (const preset of ['openwork', 'custom']) assert.ok(html.includes('/environment.html?preset=' + preset));
  const hosted = resources({reachable:true, pools:[]}, null, false);
  assert.doesNotMatch(hosted, /data-connections-panel|intent=sandboxes|environment.html/);
  const running = resources({reachable:true, authenticated:true, scopes:['sandboxes:write'], pools:[{pool:'dev',adapter:'devhost',enabled:true}]}, null, true);
  assert.match(running, /href="\/#projects"/);
});

test('setup help follows the visible step and omits unrecognized text', async () => {
  const {askOpenWorkHref} = await import('../../internal/dashboard/static/ask-openwork.js');
  for (const [screen,step] of [['Set up providers','Connection'],['Environment planner','Services']]) {
    const doc = {querySelector(s) { return s.includes('[aria-current="step"]') ? {textContent:step} : null; }};
    const prompt = new URL(askOpenWorkHref(screen,doc)).searchParams.get('prompt');
    assert.ok(prompt.includes(step + ' step in ' + screen));
    doc.querySelector = s => s.includes('[aria-current="step"]') ? {textContent:'private account'} : null;
    doc.querySelectorAll = () => [];
    assert.ok(!new URL(askOpenWorkHref(screen,doc)).searchParams.get('prompt').includes('private account'));
  }
});

test('project activity follows all running placements and keeps project and provider boundaries', async () => {
  const {runningByProject} = await import('../../cmd/differently/localconsole/project-activity.js');
  const pages = [
    {items:[{id:'s1',projectId:'a',status:'running',adapter:'daytona',pool:'west'}, {id:'s2',projectId:'b',status:'running',adapter:'devhost'}, {id:'s3',projectId:'a',status:'stopped',adapter:'aws'}], nextCursor:'s3'},
    {items:[{id:'s1',projectId:'a',status:'running',adapter:'daytona'}, {id:'s4',projectId:'a',status:'running',pool:'gcp-prod'}]},
  ];
  const paths=[];
  const byProject = await runningByProject(async path => {paths.push(path); return pages.shift();});
  assert.equal(byProject.get('a').count,2);
  assert.deepEqual([...byProject.get('a').providers], ['Daytona', 'Provider unreported']);
  assert.deepEqual([...byProject.get('b').providers], ['Local runtime']);
  assert.match(paths[0], /status=running/);
  assert.match(paths[1], /cursor=s3/);
  await assert.rejects(runningByProject(async () => ({items:[],nextCursor:'repeat'})));
});

test('a project shows the configured hosting cloud only for a matching OpenSandbox pool', async () => {
  const {runningByProject} = await import('../../cmd/differently/localconsole/project-activity.js');
  const pools = [{pool:'cluster',adapter:'opensandbox',cloud:'azure'}, {pool:'aws-name',adapter:'daytona',cloud:'aws'}];
  const read = async () => ({items:[
    {id:'1',projectId:'p',status:'running',adapter:'opensandbox',pool:'cluster'},
    {id:'2',projectId:'p',status:'running',adapter:'opensandbox',pool:'aws-name'},
    {id:'3',projectId:'other',status:'running',adapter:'daytona'},
  ]});
  const activity = await runningByProject(read, 'p', pools);
  assert.deepEqual([...activity.get('p').providers], ['Microsoft Azure (OpenSandbox)', 'OpenSandbox']);
  assert.equal(activity.has('other'),false);
});
