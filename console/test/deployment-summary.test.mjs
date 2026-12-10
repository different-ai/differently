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
  assert.deepEqual(offline.sort(), ['/', '/cloud', '/cloud/secrets', '/demos', '/machine', '/projects', '/providers/setup', '/settings/installation', '/settings/setup-file']);
  assert.ok(!links(true, ['admin']).some(href => href.endsWith('/sandboxes/new')));
  assert.ok(!links(false, ['admin']).includes('#launch'));
  assert.ok(!links(true, ['sandboxes:read']).some(href => href.endsWith('/sandboxes/new')));
  assert.ok(navigationGroups(true, ['sandboxes:write'])[0].items.some(i => i.title === 'Projects' && i.href === '/projects'));
  const reader = links(true, ['usage:read', 'audit:read']);
  assert.ok(reader.includes('/dashboard/#usage') && reader.includes('/dashboard/#audit'));
  assert.ok(!reader.includes('/dashboard/#pools') && !reader.includes('/dashboard/#keys'));
  assert.ok(links(true, ['org:admin']).includes('/dashboard/#keys'));
  assert.ok(!links(true, ['org:admin']).includes('/dashboard/#organizations'));
  assert.ok(links(true, ['admin']).includes('/dashboard/#trust'));
  assert.ok(links(false, ['admin']).includes('#pools'));
  assert.ok(links(false, ['admin']).every(href => href.startsWith('#')));
  assert.ok(!links(true, ['admin']).some(href => href.startsWith('/#') || href.endsWith('.html')));
});

test('everyday actions stay visible and settings are grouped by intent', () => {
  const groups = navigationGroups(true, ['admin']);
  assert.deepEqual(groups[0].items.map(i => i.id), ['summary', 'projects']);
  assert.ok(groups.find(g => g.label === 'Settings').items.some(i => i.id === 'installation'));
  assert.ok(groups.find(g => g.label === 'Infrastructure').items.some(i => i.id === 'install'));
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

test('local Summary keeps sandbox providers and capacity under runtime details', async () => {
  const {resources} = await import('../../internal/dashboard/static/summary.js');
  for (const pools of [[], [{pool:'dev', adapter:'devhost', enabled:true, active:1}]]) {
    const html = resources({reachable:true, store:"ready", operator:true, pools}, null, true);
    assert.match(html, /Connected control plane · API answering, store ready/);
    assert.match(html, /<details[^>]+data-resource="compute"><summary>Runtime capacity and hourly cost<\/summary>[\s\S]*Sandbox providers/);
    assert.doesNotMatch(html, /What would you like to do|#launch|Self-host OpenWork/);
  }
  const hosted = resources({reachable:true, pools:[]}, null, false);
  assert.doesNotMatch(hosted, /data-resource="compute"|local\/provider\/setup/);
});

test('setup help follows the visible step and omits unrecognized text', async () => {
  const {askOpenWorkHref} = await import('../../internal/dashboard/static/ask-openwork.js');
  for (const [screen,step] of [['Set up providers','Connection'],['Project setup','Configuration']]) {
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

test('the home page says what Differently does until a project holds something', async () => {
  const {nothingYet} = await import('../../cmd/differently/localconsole/project-activity.js');
  const projects = [{id:'default'}, {id:'shop'}];
  const idle = new Map();
  // No project at all, and a server that starts with an empty one, are both a first visit.
  assert.equal(nothingYet({projects:[], activity:null, plans:[]}), true);
  assert.equal(nothingYet({projects, activity:idle, plans:[]}), true);
  // A saved plan or a running sandbox is something, in any project.
  assert.equal(nothingYet({projects, activity:idle, plans:[{project:{projectId:'shop'}}]}), false);
  assert.equal(nothingYet({projects, activity:new Map([['shop', {count:1}]]), plans:[]}), false);
  // Sandboxes that could not be read may be running, so it does not say nothing is here.
  assert.equal(nothingYet({projects, activity:null, plans:[]}), false);
});

test('Summary shows the applications of setup files before offering a first project', async () => {
  const {summaryLead, looseStacks, changing} = await import('../../cmd/differently/localconsole/project-activity.js');
  const handWritten = {file:'/work/ow-e2e/differently.yaml', stacks:[{name:'openwork'}, {name:'openwork-managed'}]};
  const empty = {file:'/work/empty/differently.yaml', stacks:[]};
  const idle = new Map();
  assert.equal(looseStacks({setupFiles:[handWritten, empty]}), 2);
  // No project on the server, and a setup file that names two stacks: those come first.
  assert.equal(summaryLead({projects:[], activity:null, plans:[], setupFiles:[handWritten]}), 'applications');
  // Truly nothing: a setup file with no stacks does not count.
  assert.equal(summaryLead({projects:[], activity:null, plans:[], setupFiles:[empty]}), 'first');
  assert.equal(summaryLead({projects:[], activity:null, plans:[], setupFiles:[]}), 'first');
  // A server that starts with an empty project holds nothing yet either.
  assert.equal(summaryLead({projects:[{id:'default'}], activity:idle, plans:[], setupFiles:[handWritten]}), 'applications');
  assert.equal(summaryLead({projects:[{id:'default'}], activity:idle, plans:[], setupFiles:[]}), 'first');
  // Once a project holds something, the projects lead and the setup files stay listed apart.
  assert.equal(summaryLead({projects:[{id:'shop'}], activity:idle, plans:[{project:{projectId:'shop'}}], setupFiles:[handWritten]}), 'projects');
  assert.equal(summaryLead({projects:[{id:'shop'}], activity:new Map([['shop', {count:1}]]), plans:[], setupFiles:[handWritten]}), 'projects');
  // A page reads again sooner while a stack's state is moving.
  assert.equal(changing({deployment:'in-progress'}), true);
  assert.equal(changing({deployment:'deployed', workloads:true, ready:1, desired:2}), true);
  assert.equal(changing({deployment:'deployed', workloads:true, ready:2, desired:2}), false);
  assert.equal(changing({deployment:'unknown', reason:'no-context'}), false);
});

test('deployment costs need an amount for every component in one currency', async () => {
  const {monthlyEstimate, componentStatus} = await import('../../cmd/differently/localconsole/deployment-readings.js');
  const quoted = (amount,currency='USD') => ({estimate:{monthly:amount,currency}});
  assert.equal(monthlyEstimate([quoted('10.20'),quoted('0.00'),quoted('9.80')]).value, 'USD 20.00');
  assert.equal(monthlyEstimate([quoted('10.20'),{}]).value,'Incomplete');
  assert.equal(monthlyEstimate([quoted('10'),quoted('2','EUR')]).value,'Mixed currencies');
  assert.equal(monthlyEstimate([{}]).value,'Unpriced');
  const c = {release:'services',workload:'Deployment/app-cache'};
  assert.equal(componentStatus(c,{state:'deployed',workloads:[{name:c.workload,ready:1,desired:2}]}).label,'1 of 2 ready');
  assert.equal(componentStatus(c,{state:'failed',workloads:[{name:c.workload,ready:2,desired:2}]}).label,'Release failed');
  assert.equal(componentStatus(c,{state:'No Helm release found',workloads:[]}).label,'Planned');
  assert.equal(componentStatus(c,{state:'Unknown',partial:true}).label,'Unverified');
  assert.equal(componentStatus({...c,external:true},{state:'deployed'}).label,'External connection');
  assert.equal(componentStatus({dependency:true,release:'openwork'},{state:'deployed'}).label,'Configured');
});

test('deployment headline distinguishes a plan, unavailable readings and incomplete rollouts', async () => {
  const {deploymentStatus, componentStatus} = await import('../../cmd/differently/localconsole/deployment-readings.js');
  assert.equal(deploymentStatus([{state:'No Helm release found'}]).value, 'Planned');
  assert.equal(deploymentStatus([{state:'deployed', attention:true}]).value, 'Needs attention');
  assert.equal(deploymentStatus([{state:'failed'}]).value, 'Needs attention');
  assert.equal(deploymentStatus([{state:'pending-install'}]).value, 'In progress');
  assert.equal(deploymentStatus([{state:'Unknown'}]).value, 'Unverified');
  assert.deepEqual(deploymentStatus([{state:'deployed'}, {state:'Unknown'}]), {value:'1 deployed', detail:'1 of 2 Helm releases checked'});
  assert.equal(componentStatus({clusterTarget:'west'}, {reachable:true}).label, 'API ready');
  assert.equal(componentStatus({clusterTarget:'west'}, {reachable:false}).label, 'Unverified');
});

test('a DNS entry says what differently status says of its records', async () => {
  const {componentStatus, dnsRecordLine} = await import('../../cmd/differently/localconsole/deployment-readings.js');
  const entry = {dnsEntry:'acme'};
  assert.equal(componentStatus(entry).label, 'Checking…');
  assert.deepEqual(componentStatus(entry, {state:'matches', text:'every record matches'}), {label:'Records match', detail:'Every record matches.', tone:'good'});
  assert.equal(componentStatus(entry, {state:'differs', text:'1 of 2 records differ'}).tone, 'warn');
  assert.equal(componentStatus(entry, {state:'waiting', text:'no record of the entry is known yet'}).label, 'Waiting');
  // A provider the console cannot read is unknown, never a failure.
  assert.deepEqual(componentStatus(entry, {state:'unknown', text:'the provider could not be read'}), {label:'Unknown', detail:'The provider could not be read.', tone:''});
  assert.equal(dnsRecordLine({action:'create', host:'notes.acme.com', type:'A', after:'203.0.113.7'}), 'create notes.acme.com A: (absent) → 203.0.113.7');
  assert.equal(dnsRecordLine({action:'update', host:'acme.com', type:'ALIAS', before:'old.elb.amazonaws.com', after:'new.elb.amazonaws.com', aliasZone:'Z2'}), 'update acme.com ALIAS: old.elb.amazonaws.com → new.elb.amazonaws.com in hosted zone Z2');
});

test('deployment help shares aggregate coverage for the selected setup', () => {
  const doc = {querySelector: () => ({dataset:{components:'4', priced:'3', filename:'private.yaml'}})};
  for (const screen of ['Summary']) {
    const prompt = promptFor(screen, doc);
    assert.match(prompt, /4 components, 3 with monthly estimates/);
    assert.doesNotMatch(prompt, /private.yaml/);
  }
});

test('saved-plan help describes the next action without sharing project or file names', async () => {
  const {setupStep} = await import('../../internal/dashboard/static/ask-openwork.js');
  const doc = {querySelector: key => key === '#saved' ? {hidden:false, textContent:'/private/project/file.yaml'} : null, querySelectorAll: () => []};
  assert.equal(setupStep(doc), 'Saved plan');
  const prompt = promptFor('Project setup', doc);
  assert.match(prompt, /Saved plan.*review this plan/);
  assert.doesNotMatch(prompt, /file.yaml|private/);
});
