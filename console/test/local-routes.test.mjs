import assert from 'node:assert/strict';
import test from 'node:test';
import { fromHash, paths, planPath, projectPath, projectViews, sandboxPath, screen, setupPath, setupRoute } from '../../cmd/differently/localconsole/routes.js';
import { projectTabs, tabHref } from '../../cmd/differently/localconsole/project-page.js';
import { measureLines } from '../../cmd/differently/localconsole/project-health.js';
import { navigationGroups } from '../../internal/dashboard/static/navigation.js';

test('every screen of the local console has a path, and the path names the screen', () => {
  for (const [page, path] of Object.entries(paths)) {
    const own = !['providers', 'demos', 'plans'].includes(page);
    assert.deepEqual(screen(path), own ? { page } : undefined, path);
  }
  assert.deepEqual(screen(projectPath('prj_1')), { page: 'projects', project: 'prj_1' });
  assert.deepEqual(screen(projectPath('prj_1', 'sandboxes')), { page: 'projects', project: 'prj_1', view: 'sandboxes' });
  // Overview is the project's own path; each other tab has one of its own.
  assert.deepEqual(projectTabs.map(([view]) => view), ['', ...projectViews]);
  for (const view of projectViews) assert.deepEqual(screen(projectPath('prj_1', view)), { page: 'projects', project: 'prj_1', view });
  assert.equal(screen('/projects/prj_1/costs/more'), undefined);
  assert.deepEqual(screen('/projects/prj_1/configuration'), { page: 'projects', project: 'prj_1', view: 'configuration' });
  assert.equal(screen('/stacks'), undefined);
  // A tab keeps the chosen environment, and what was asked of it.
  // A project has one environment, so no address names one.
  assert.equal(tabHref('prj_1', ''), '/projects/prj_1');
  assert.equal(tabHref('prj_1', 'costs'), '/projects/prj_1/costs');
  assert.equal(tabHref('prj_1', 'activity', { revision: 2 }), '/projects/prj_1/activity?revision=2');
  assert.equal(tabHref('prj_1', 'configuration', { review: '1' }), '/projects/prj_1/configuration?review=1');
  assert.equal(tabHref('prj_1', 'health'), '/projects/prj_1/health');
  assert.ok(projectViews.includes('health'));
  assert.deepEqual(screen(sandboxPath('prj_1')), { page: 'launch', project: 'prj_1' });
  assert.deepEqual(screen(sandboxPath()), { page: 'launch' });
  assert.deepEqual(screen(projectPath('team a/b')), { page: 'projects', project: 'team a/b' });
  // Project setup and a saved plan are another document's.
  for (const path of [setupPath(), setupPath('prj_1'), setupPath('prj_1', 'openwork', 'provider'), '/projects/prj_1/plans/team', '/projects/prj_1/unknown', '/nothing', '/projects/']) {
    assert.equal(screen(path), undefined, path);
  }
});

test('project setup has a path for each start and step, and a saved plan for its project or file', () => {
  assert.equal(setupPath(), '/projects/new');
  assert.equal(setupPath('prj_1'), '/projects/prj_1/add');
  assert.equal(setupPath('prj_1', 'openwork'), '/projects/prj_1/add/openwork');
  assert.equal(setupPath('prj_1', 'sandboxes', 'capacity'), '/projects/prj_1/add/sandboxes/capacity');
  assert.equal(setupPath(undefined, 'custom', 'review'), '/projects/new/custom/review');
  assert.deepEqual(setupRoute('/projects/new'), { start: undefined, step: undefined });
  assert.deepEqual(setupRoute('/projects/prj_1/add/openwork/configuration'), { project: 'prj_1', start: 'openwork', step: 'configuration' });
  assert.deepEqual(setupRoute('/projects/new/custom/review'), { start: 'custom', step: 'review' });
  const owned = { name: 'team-openwork', file: '/home/ada/plans/team-openwork/differently.yaml', project: { projectId: 'prj_1' } };
  assert.equal(planPath(owned), '/projects/prj_1/plans/team-openwork');
  assert.deepEqual(setupRoute(planPath(owned)), { project: 'prj_1', plan: 'team-openwork' });
  const loose = new URL(planPath({ name: 'loose', file: '/home/ada/plans/loose/differently.yaml' }), 'http://127.0.0.1');
  assert.equal(loose.pathname, '/plans');
  assert.deepEqual(setupRoute(loose.pathname, loose.search), { plan: '/home/ada/plans/loose/differently.yaml' });
  assert.deepEqual(setupRoute('/plans'), { open: true });
});

test('the menu links to the same paths, and an address from before paths opens its path', () => {
  const menu = navigationGroups(true, ['admin']).flatMap(group => group.items).filter(item => !item.href.startsWith('/dashboard/'));
  for (const { id, href } of menu) {
    const page = { install: 'providers' }[id] || id;
    assert.equal(href, paths[page], id);
  }
  assert.equal(fromHash('#summary'), '/');
  assert.equal(fromHash('#start'), '/tour');
  assert.equal(fromHash('#cloud-secrets'), '/cloud/secrets');
  assert.equal(fromHash('#projects?project=prj_1'), '/projects/prj_1');
  assert.equal(fromHash('#projects?project=prj_1&view=sandboxes'), '/projects/prj_1/sandboxes');
  assert.equal(fromHash('#launch?project=prj_1'), '/projects/prj_1/sandboxes/new');
  assert.equal(fromHash('#launch'), '/sandboxes/new');
  assert.equal(fromHash('#summary-body'), undefined);
});

test('a health reading says what is known and names what is not, never a zero', () => {
  assert.deepEqual(measureLines({ used: '481 MiB', limit: '512 MiB', request: '256 MiB', percent: 94 }),
    ['481 MiB in use', '94% of its 512 MiB limit', '256 MiB requested']);
  // No limit: no percentage, and the missing limit is said.
  assert.deepEqual(measureLines({ used: '24 MiB', unset: 'No memory request or limit set' }), ['24 MiB in use', 'No memory request or limit set']);
  // No metrics source: the limit is still known, the use is named as not measured.
  assert.deepEqual(measureLines({ limit: '512 MiB', unmeasured: 'Not measured: the cluster has no metrics source that answered' }),
    ['Not measured: the cluster has no metrics source that answered', 'Limit 512 MiB']);
  // Some containers read, some not: the sum that was read, then what is missing.
  assert.deepEqual(measureLines({ used: '576 MiB', limit: '2 GiB', unmeasured: '1 of 4 containers has no reading yet' }),
    ['576 MiB in use', 'Limit 2 GiB', '1 of 4 containers has no reading yet']);
  // A node is read against what it can allocate.
  assert.deepEqual(measureLines({ used: '5 GiB', limit: '13 GiB', percent: 38 }, 'node'), ['5 GiB in use', '38% of the 13 GiB it can allocate']);
  assert.deepEqual(measureLines({ limit: '13 GiB', unmeasured: 'No reading yet for this node' }, 'node'), ['No reading yet for this node', 'Can allocate 13 GiB']);
});

test('a plan on a container service is offered its infrastructure review before its services', async () => {
  const { planStage } = await import('../../cmd/differently/localconsole/cards.js');
  const cloud = { outline: { next: 'infrastructure' } };
  // A container service is read from its target's state, which answers
  // "not deployed" whether or not the target's network exists. Until the
  // stack is deployed the infrastructure review leads: the stack's own
  // review refuses before it, with nowhere to go from there.
  for (const deployment of ['none', 'unknown']) {
    assert.equal(planStage(cloud, { platform: 'ecs', deployment }), 'infrastructure', deployment);
  }
  for (const deployment of ['deployed', 'failed', 'in-progress']) {
    assert.equal(planStage(cloud, { platform: 'cloud-run', deployment }), 'services', deployment);
  }
  // The infrastructure apply ends by connecting this machine to the
  // target's cluster: with its context here, the services are next.
  assert.equal(planStage(cloud, { platform: 'ecs', deployment: 'none', connected: true }), 'services');
  // A cluster is as before: its services once this machine reaches it.
  assert.equal(planStage(cloud, undefined), 'infrastructure');
  assert.equal(planStage(cloud, { deployment: 'unknown' }), 'infrastructure');
  assert.equal(planStage(cloud, { deployment: 'unknown', reason: 'unreachable' }), 'services');
  assert.equal(planStage(cloud, { deployment: 'none' }), 'services');
  // A plan with no infrastructure of its own has only its services.
  assert.equal(planStage({ outline: { next: 'services' } }, { platform: 'ecs', deployment: 'none' }), 'services');
});
