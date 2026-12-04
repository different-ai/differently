import assert from 'node:assert/strict';
import test from 'node:test';
import { fromHash, paths, planPath, projectPath, projectViews, sandboxPath, screen, setupPath, setupRoute } from '../../cmd/differently/localconsole/routes.js';
import { projectTabs, tabHref } from '../../cmd/differently/localconsole/project-page.js';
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
