// Builds the Starlight content tree from the repository so docs stay single-sourced:
//   ../docs/**/*.md          -> docs/**            (README.md becomes the section index)
//   ../sdk/*/README.md       -> docs/sdks/*
//   ../api/openapi.yaml      -> docs/reference/api
//   ../cmd/differently       -> docs/reference/cli (from the CLI's own --help, needs Go)
//   ./pages-src/**           -> hand-written pages (Go SDK, notes)
// Relative links are rewritten to site routes, or to GitHub for files outside the site.
//
// It also writes what programs read instead of people, into public/ (git-ignored):
//   docs/**/index.md         every docs page as Markdown, at the page's address plus index.md
//   llms.txt                 an index of those pages (llmstxt.org)
//   agents.txt               docs/guides/agents.md as plain text
//   skills/<name>/           ../skills/<name>/, the Agent Skills people add to their agents
//   install.sh               ../install.sh
//   compose.yaml             ../deploy/compose/compose.yaml
//
// The build fails when a `differently` command or flag in AGENT_PAGES is not
// in the help of the CLI built from this tree, or when a skill's SKILL.md
// breaks the Agent Skills specification (https://agentskills.io/specification).
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import YAML from 'yaml';

const site = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const repo = path.resolve(site, '..');
const out = path.join(site, 'src/content/docs/docs');
const pub = path.join(site, 'public');
const ORIGIN = 'https://different-ai.github.io';
const BASE = '/differently';
const GITHUB = 'https://github.com/different-ai/differently';
const BRANCH = 'pre-release';

// What agents read to set Differently up for a person. Every `differently`
// command in them is checked against the CLI's help.
const AGENT_PAGES = [
  'docs/guides/agents.md',
  'docs/guides/quickstart.md',
  'docs/explainer.md',
  'README.md',
  'skills/differently/SKILL.md',
];

// Repository files that have their own page on the site.
const special = {
  'api/openapi.yaml': 'reference/api',
  'sdk/typescript/README.md': 'sdks/typescript',
  'sdk/python/README.md': 'sdks/python',
  'console/README.md': 'guides/console',
  'pkg/client/client.go': 'sdks/go',
  'pkg/client': 'sdks/go',
  'README.md': '',
};

function routeFor(repoPath) {
  repoPath = repoPath.replace(/\/$/, '');
  if (repoPath in special) return special[repoPath];
  if (repoPath === 'docs') return '';
  if (repoPath.startsWith('docs/')) {
    const rel = repoPath.slice(5);
    if (rel.endsWith('.md')) return rel.replace(/(^|\/)README\.md$/, '').replace(/\.md$/, '');
    if (fs.existsSync(path.join(repo, repoPath)) && fs.statSync(path.join(repo, repoPath)).isDirectory()) return rel;
  }
  return null;
}

function rewriteLinks(md, fromRepoPath) {
  const dir = path.posix.dirname(fromRepoPath);
  return md.replace(/(!?)\]\(([^)\s]+)((?:\s+"[^"]*")?)\)/g, (all, bang, target, title) => {
    if (/^(https?:|mailto:|#)/.test(target)) return all;
    const [p, hash = ''] = target.split('#');
    const resolved = path.posix.normalize(path.posix.join(dir, p));
    const route = bang ? null : routeFor(resolved);
    let url;
    if (route !== null) {
      url = `${BASE}/docs/${route ? route + '/' : ''}`;
    } else {
      const abs = path.join(repo, resolved);
      const kind = fs.existsSync(abs) && fs.statSync(abs).isDirectory() ? 'tree' : bang ? 'raw' : 'blob';
      url = `${GITHUB}/${kind}/${BRANCH}/${resolved}`;
    }
    return `${bang}](${url}${hash ? '#' + hash : ''}${title})`;
  });
}

// Literal text inside a RegExp: the dots of a host name must not match any character.
const escapeRe = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
const SITE_RE = escapeRe(`${ORIGIN}${BASE}`);

const escapeHtml = (s) => s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');

// ```mermaid fences become <pre class="mermaid">, rendered client-side by public/mermaid-init.js.
const mermaid = (md) =>
  md.replace(/^```mermaid\n([\s\S]*?)^```\s*$/gm, (_, src) => `<pre class="mermaid">${escapeHtml(src.trimEnd())}</pre>\n`);

function page(fromRepoPath, md, extra = {}) {
  let title = extra.title;
  const h1 = md.match(/^# (.+)\n/m);
  if (h1 && md.indexOf(h1[0]) === md.search(/\S/)) {
    title ??= h1[1].trim();
    md = md.replace(h1[0], '');
  }
  title ??= path.basename(fromRepoPath, '.md');
  const fm = { title: title.replace(/`/g, ''), ...extra, ...(extra.title ? { title: extra.title } : {}) };
  const front = Object.entries(fm).map(([k, v]) => `${k}: ${typeof v === 'object' ? JSON.stringify(v) : JSON.stringify(v)}`).join('\n');
  const source = `\n\n---\n\n<small>Source: [\`${fromRepoPath}\`](${GITHUB}/blob/${BRANCH}/${fromRepoPath})</small>\n`;
  return `---\n${front}\n---\n${mermaid(rewriteLinks(md, fromRepoPath))}${fromRepoPath.endsWith('.md') ? source : ''}`;
}

function write(route, content) {
  const file = path.join(out, route ? `${route}.md` : 'index.md');
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.writeFileSync(file, content);
}

function walk(dir) {
  return fs.readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
    e.isDirectory() ? walk(path.join(dir, e.name)) : [path.join(dir, e.name)],
  );
}

fs.rmSync(out, { recursive: true, force: true });

// 1. docs/
for (const abs of walk(path.join(repo, 'docs')).filter((f) => f.endsWith('.md'))) {
  const rel = path.relative(repo, abs).split(path.sep).join('/');
  let route = routeFor(rel);
  const extra = {};
  if (route === '' || route.endsWith('/') || rel.endsWith('README.md')) route = route ? `${route}/index` : '';
  // Section indexes go first in the sidebar.
  if (rel.endsWith('README.md')) extra.sidebar = { order: 0, label: 'Overview' };
  write(route, page(rel, fs.readFileSync(abs, 'utf8'), extra));
}

// 2. SDK READMEs
for (const [lang, title] of [['typescript', 'TypeScript SDK'], ['python', 'Python SDK']]) {
  const rel = `sdk/${lang}/README.md`;
  write(`sdks/${lang}`, page(rel, fs.readFileSync(path.join(repo, rel), 'utf8'), { title }));
}
write('guides/console', page('console/README.md', fs.readFileSync(path.join(repo, 'console/README.md'), 'utf8'), { title: 'Admin console' }));

// 3. Hand-written pages
const hand = path.join(site, 'pages-src');
for (const abs of walk(hand)) {
  const rel = path.relative(hand, abs).split(path.sep).join('/');
  fs.mkdirSync(path.dirname(path.join(out, rel)), { recursive: true });
  fs.copyFileSync(abs, path.join(out, rel));
}

// 4. API reference from OpenAPI
write('reference/api', apiPage(YAML.parse(fs.readFileSync(path.join(repo, 'api/openapi.yaml'), 'utf8'))));

// 5. CLI reference from the CLI's own help output. The pages agents follow
// may name only commands and flags that help shows.
const cli = cliHelp();
write('reference/cli', cliPage(cli));
checkCommands(cli, AGENT_PAGES);

// 6. The same pages for programs: Markdown twins, llms.txt, agents.txt, the
// skill, install.sh, compose.yaml
copySkills();
const twins = markdownTwins();
fs.writeFileSync(path.join(pub, 'llms.txt'), llmsTxt(twins));
fs.writeFileSync(path.join(pub, 'agents.txt'), twins.get('guides/agents/').text);
fs.copyFileSync(path.join(repo, 'install.sh'), path.join(pub, 'install.sh'));
fs.copyFileSync(path.join(repo, 'deploy/compose/compose.yaml'), path.join(pub, 'compose.yaml'));

console.log(`synced docs into ${path.relative(site, out)}`);

// markdownTwins writes each generated page to public/docs/<route>/index.md
// with absolute links, so a program that fetched one page can follow its
// links and stay in Markdown. It returns the pages by route ('' is the docs
// home, 'guides/quickstart/' a page).
function markdownTwins() {
  const dir = path.join(pub, 'docs');
  fs.rmSync(dir, { recursive: true, force: true });
  const unescapeHtml = (t) => t.replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&amp;/g, '&');
  // Notes to maintainers. Repeated until nothing is left, so removing one
  // comment cannot leave the start of another behind.
  const withoutComments = (t) => {
    for (let before; before !== t; ) {
      before = t;
      t = t.replace(/<!--[\s\S]*?-->\n?/g, '');
    }
    return t;
  };
  const pages = new Map();
  for (const abs of walk(out).filter((f) => f.endsWith('.md'))) {
    const rel = path.relative(out, abs).split(path.sep).join('/');
    const route = rel.replace(/(^|\/)index\.md$/, '$1').replace(/\.md$/, '/');
    const [, front, body] = fs.readFileSync(abs, 'utf8').match(/^---\n([\s\S]*?)\n---\n([\s\S]*)$/);
    const { title, description } = YAML.parse(front);
    const md = withoutComments(body)
      .replace(/<pre class="mermaid">([\s\S]*?)<\/pre>\n/g, (_, src) => '```mermaid\n' + unescapeHtml(src) + '\n```\n')
      .replace(/<small>(Source: .*)<\/small>/, '$1')
      .replace(new RegExp(`\\]\\(${escapeRe(BASE)}/`, 'g'), `](${ORIGIN}${BASE}/`)
      .replace(new RegExp(`\\]\\(${SITE_RE}/docs/((?:[^)\\s#/]+/)*)(?=[#)\\s])`, 'g'), (_, r) => `](${ORIGIN}${BASE}/docs/${r}index.md`);
    const text = `# ${title}\n\n${description ? `> ${description}\n\n` : ''}${md.trim()}\n`;
    const file = path.join(dir, route, 'index.md');
    fs.mkdirSync(path.dirname(file), { recursive: true });
    fs.writeFileSync(file, text);
    pages.set(route, { title, description, text, url: `${ORIGIN}${BASE}/docs/${route}index.md` });
  }
  checkSiteLinks(pages);
  return pages;
}

// checkSiteLinks fails the build when generated Markdown links to an address
// on this site that the build will not produce. The docs write such links in
// full (https://...), which Starlight's link check skips.
function checkSiteLinks(pages) {
  const custom = fs.readdirSync(path.join(site, 'src/pages')).map((f) => (f === 'index.astro' ? '' : f.replace(/\.astro$/, '/')));
  const exists = (p) =>
    p.startsWith('docs/') && /(^|\/)(index\.md)?$/.test(p)
      ? pages.has(p.slice(5).replace(/index\.md$/, ''))
      : custom.includes(p) || ['llms.txt', 'agents.txt', 'install.sh', 'compose.yaml'].includes(p) || fs.existsSync(path.join(pub, p));
  const broken = [];
  for (const [route, page] of pages)
    for (const [url] of page.text.matchAll(new RegExp(`${SITE_RE}/[^\\s)>"'\`|]*`, 'g'))) {
      const p = url.slice(`${ORIGIN}${BASE}/`.length).split(/[#?]/)[0].replace(/[.,;:]+$/, '');
      if (!exists(p)) broken.push(`docs/${route}: ${url}`);
    }
  if (broken.length) throw new Error(`links to pages this site does not have:\n  ${broken.join('\n  ')}`);
}

// llmsTxt lists the pages an assistant should read, most useful first. A
// route that no longer has a page fails the build, so the list cannot rot.
function llmsTxt(pages) {
  const link = (route, note, label) => {
    const page = pages.get(route);
    if (!page) throw new Error(`llms.txt lists docs/${route}, which has no page`);
    return `- [${label ?? page.title}](${page.url}): ${note}`;
  };
  return `# Differently

> Differently is open-source infrastructure you control. Applications and agents use one API for sandboxes. Operators choose where sandboxes run across their own infrastructure and approved hosted providers, with shared quotas, placement policy and audit. It also deploys applications from their Helm chart into the operator's own AWS, Google Cloud or Azure account. Apache-2.0, self-hosted, pre-release.

Install with \`brew install different-ai/tap/differently\` or \`curl -fsSL ${ORIGIN}${BASE}/install.sh | sh\`. For a first sandbox, \`differently run -- echo hello\` uses a local dev server when no server is configured. \`differently-server --dev\` keeps one running for the commands that follow. Dev mode runs trusted commands on this machine without isolation.

Copy into a coding agent:

> Read ${ORIGIN}${BASE}/agents.txt. Install Differently, open the local console, and help me try my first sandbox. Then show me what else I can do with it.

For agents: the CLI covers everything, so do setup and management in the terminal, with \`-o json\` and \`differently wait\`. The local console is for the person, and much of Differently's care went into making their clouds and deployments plain to read there. \`differently console\` opens it in a window of its own on their machine; \`differently console show SCREEN [PROJECT] [--highlight WORDS]\` brings that window to the screen that answers their question (what is connected, what is deployed, where to change a setting). Never open the console in a browser of your own.

Every page below is Markdown. Add \`index.md\` to a docs page address to read its Markdown version.

## Start here

${link('explainer/', 'what a sandbox is, where it runs and how placement works')}
${link('vocabulary/', 'one word for each thing: what every term means, the familiar word it matches and the words that are retired')}
${link('guides/quickstart/', 'install the CLI, run a first sandbox and open the local console')}
${link('guides/local-console/', 'how differently console opens its own window, how an agent shows a screen with differently console show, the session link, and the address of every screen')}
- [Instructions for agents](${ORIGIN}${BASE}/agents.txt): which option fits a person, then step-by-step tasks with checks: install, call it from code, run sandboxes for a team, deploy an application from its chart with or without a cluster, automatic updates, DNS for a stack's domain and GitHub Actions
- [Agent skill](${ORIGIN}${BASE}/skills/differently/SKILL.md): the same as an Agent Skill (agentskills.io) to add to Claude Code or any agent that reads skills, so it knows Differently without being pointed at this page
- [Install script](${ORIGIN}${BASE}/install.sh): installs the CLI and the server from the newest GitHub release, with a checksum check
${link('faq/', 'short answers on snapshots across providers, switching, outages, trust and readiness')}
${link('features/', 'what the control plane does, feature by feature')}

## Use it

${link('reference/api/', 'every HTTP route, parameter and schema, generated from the OpenAPI contract')}
- [OpenAPI contract](https://raw.githubusercontent.com/different-ai/differently/${BRANCH}/api/openapi.yaml): the machine-readable API description; a running server serves it at /openapi.yaml
${link('reference/cli/', 'every differently command and flag, generated from its help output')}
${link('sdks/typescript/', 'install, quickstart, streaming, errors')}
${link('sdks/python/', 'install, quickstart, streaming, errors')}
${link('sdks/go/', 'the Go client the CLI is built on')}
${link('guides/workspaces/', 'checkpoint sandbox files and reopen the workspace on a compatible pool')}
${link('stacks/deploy/', 'configure an application from its Helm chart and review the changes before applying')}
${link('stacks/without-a-cluster/', 'deploy an application from its Helm chart with no Kubernetes cluster, on ECS on Fargate, Cloud Run or Azure Container Apps')}
${link('stacks/updates/', 'keep a deployed application on the newest version a range allows, from its author\'s signed update feed, inside a window')}
${link('stacks/ci/', 'a diff on each pull request and an apply on each merge, signing in to the cloud with no stored key')}
${link('guides/openwork/', 'follow the OpenWork Den installation verified through first sign-in on local Kubernetes')}
${link('guides/baselines/', 'one template name for each provider\'s own image or snapshot, and what stays on its pool')}
${link('guides/organization-onboarding/', 'organizations, projects, quotas, scoped keys and policies')}
${link('guides/keys-and-providers/', 'storing provider keys, switching providers, rotating keys')}
${link('guides/installation/', 'one version-controlled differently.yaml as the source for clusters and setup, with differently init, open and installation')}
${link('guides/setup-file/', 'pools, policies, templates, organizations and quotas in a file, with differently diff and apply')}
${link('guides/infrastructure-file/', 'the clusters and networks of AWS, Google Cloud and Azure targets in differently.yaml, with differently cloud diff and apply')}

## Deploy and operate

${link('deploy/', 'where it can run and what is tested, documented or unverified', 'Deployment overview')}
${link('deploy/docker/', 'one server and one OpenSandbox runtime on a Docker host, from one file, with no database to run: the smallest setup that isolates sandboxes')}
- [Compose file](${ORIGIN}${BASE}/compose.yaml): the file that guide downloads, with both config files inside it
${link('deploy/single-vm/', 'k3s, OpenSandbox and Differently on one machine')}
${link('deploy/kubernetes/', 'the Helm chart on an existing cluster')}
${link('deploy/prerequisites/', 'what a Kubernetes installation needs: a cluster, a volume and a sandbox runtime; Postgres only for several replicas')}
${link('deploy/day-2/', 'upgrades, migrations, backups, drains, uninstall')}
${link('guides/opensandbox-pools/', 'the default private runtime and its options')}
${link('guides/hybrid-overflow/', 'approving Daytona or Freestyle as policy-gated external capacity')}
${link('providers/', 'every backend, with its tested status, capabilities and configuration', 'Provider catalog')}
${link('security/hardening-checklist/', 'what to do before production')}

## How it works

${link('architecture/', 'layers, components, request lifecycle, state machine', 'Architecture')}
${link('scheduling/placement-policy/', 'how policies merge and how a pool is chosen')}
${link('scheduling/capacity/', 'pool slots, the resume queue, preemption and lifecycle limits')}
${link('security/trust-model/', 'threats, boundaries, enforced controls, residual risks')}
${link('storage-and-lifecycle/', 'persistence, snapshots, fork, portability limits')}
${link('adapters/specification/', 'the backend contract and the HTTP plugin protocol')}

## Optional

${link('feature-parity/', 'Differently next to other sandbox products, and the backend capability matrix')}
${link('competitive-landscape/', 'ownership models and where Differently fits')}
${link('roadmap/', 'phases and current status')}
${link('maintaining/', 'for people and agents changing Differently itself')}
- [Source code](${GITHUB}): the repository; AGENTS.md there is the entry point for contributors
`;
}

function apiPage(spec) {
  const ref = (r) => r.split('/').pop();
  const typeOf = (s) => {
    if (!s) return '';
    if (s.$ref) return `[\`${ref(s.$ref)}\`](#${ref(s.$ref).toLowerCase()})`;
    if (s.type === 'array') return `${typeOf(s.items)}[]`;
    if (s.enum) return s.enum.map((v) => `\`${v}\``).join(' \\| ');
    if (s.oneOf || s.anyOf) return (s.oneOf || s.anyOf).map(typeOf).join(' \\| ');
    const t = Array.isArray(s.type) ? s.type.join(' \\| ') : s.type || 'object';
    return `\`${t}${s.format ? ` (${s.format})` : ''}\``;
  };
  const cell = (s = '') => String(s).replace(/\n+/g, ' ').replace(/[\\|]/g, '\\$&').trim();
  const resolveParam = (p) => (p.$ref ? spec.components.parameters[ref(p.$ref)] : p);
  const lines = [
    '---',
    'title: HTTP API reference',
    `description: ${JSON.stringify(spec.info.summary)}`,
    '---',
    '',
    `Generated from [\`api/openapi.yaml\`](${GITHUB}/blob/${BRANCH}/api/openapi.yaml) (OpenAPI ${spec.openapi}, API ${spec.info.version}). A running server also serves the contract at \`/openapi.yaml\`.`,
    '',
    spec.info.description.trim(),
    '',
  ];
  const methods = ['get', 'post', 'put', 'patch', 'delete'];
  for (const tag of spec.tags.map((t) => t.name)) {
    const ops = [];
    for (const [p, item] of Object.entries(spec.paths))
      for (const m of methods) if (item[m] && (item[m].tags || ['Other']).includes(tag)) ops.push([p, m, item[m], item]);
    if (!ops.length) continue;
    lines.push(`## ${tag}`, '');
    for (const [p, m, op, item] of ops) {
      lines.push(`### ${op.summary || `${m.toUpperCase()} ${p}`}`, '', `\`${m.toUpperCase()} ${p}\`${op.security?.length === 0 ? ' · no authentication' : ''}`, '');
      if (op.description) lines.push(op.description.trim(), '');
      const params = [...(item.parameters || []), ...(op.parameters || [])].map(resolveParam);
      if (params.length) {
        lines.push('| Parameter | In | Type | Description |', '|---|---|---|---|');
        for (const pr of params) lines.push(`| \`${pr.name}\`${pr.required ? ' *' : ''} | ${pr.in} | ${typeOf(pr.schema)} | ${cell(pr.description)} |`);
        lines.push('');
      }
      const body = op.requestBody?.content;
      if (body) for (const [ct, c] of Object.entries(body)) lines.push(`**Request body** (\`${ct}\`): ${typeOf(c.schema) || 'raw bytes'}`, '');
      const res = Object.entries(op.responses || {});
      if (res.length) {
        lines.push('| Status | Response |', '|---|---|');
        for (const [code, r0] of res) {
          const r = r0.$ref ? spec.components.responses[ref(r0.$ref)] : r0;
          const schema = r.content && Object.values(r.content)[0]?.schema;
          lines.push(`| ${code} | ${cell(r.description)}${schema ? ` — ${typeOf(schema)}` : ''} |`);
        }
        lines.push('');
      }
    }
  }
  lines.push('## Schemas', '');
  for (const [name, s] of Object.entries(spec.components.schemas || {})) {
    lines.push(`### ${name}`, '');
    if (s.description) lines.push(s.description.trim(), '');
    if (s.properties) {
      lines.push('| Field | Type | Description |', '|---|---|---|');
      for (const [f, fs_] of Object.entries(s.properties))
        lines.push(`| \`${f}\`${(s.required || []).includes(f) ? ' *' : ''} | ${typeOf(fs_)} | ${cell(fs_.description)} |`);
      lines.push('');
    } else lines.push(`Type: ${typeOf(s)}`, '');
  }
  lines.push('Fields and parameters marked `*` are required.', '');
  return lines.join('\n');
}

// subcommandsOf reads the commands a help text lists. Cobra prints them after
// "Usage:", under "Available Commands:" or under a group's title such as
// "Deploy applications from the setup file:"; examples in the description
// above "Usage:" are not commands.
function subcommandsOf(text) {
  const after = text.split(/^Usage:\n/m)[1] ?? '';
  const names = [];
  for (const block of after.split(/\n\n+/)) {
    const [title, ...rows] = block.split('\n');
    if (!/^[A-Z][^:]*:$/.test(title) || /^(Usage|Aliases|Examples|Flags|Global Flags):$/.test(title)) continue;
    for (const row of rows) {
      const name = row.match(/^ {2}([a-z][a-z0-9-]*)\s/)?.[1];
      if (name && !['help', 'completion'].includes(name)) names.push(name);
    }
  }
  return names;
}

// cliHelp builds the CLI from this tree and returns every command's help, by
// its path: [] is differently itself, ['cloud', 'dns'] is differently cloud dns.
// The build is removed afterwards: at 85 MB a build, one left behind by each
// site build fills a disk.
function cliHelp() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'differently-cli-'));
  try {
    const bin = path.join(dir, 'differently');
    execFileSync('go', ['build', '-o', bin, './cmd/differently'], { cwd: repo, stdio: 'inherit' });
    const help = (args) => execFileSync(bin, [...args, '--help'], { encoding: 'utf8', env: { ...process.env, HOME: os.tmpdir() } });
    const sections = [];
    const visit = (args) => {
      const text = help(args);
      sections.push([args, text]);
      for (const name of subcommandsOf(text)) visit([...args, name]);
    };
    visit([]);
    return sections;
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}

// checkCommands fails the build when a page agents follow runs a command, or
// passes a flag, that the CLI's help does not list. It reads inline code and
// code blocks, and each command of a line joined by &&, ||, ; or |.
// Upper-case words (NAME, PATH) and <placeholders> are arguments.
function checkCommands(sections, files) {
  const helpOf = new Map(sections.map(([args, text]) => [args.join(' '), text]));
  const flagsOf = (text) => {
    const flags = new Set();
    const from = text.search(/^Flags:$/m);
    for (const m of text.slice(from < 0 ? 0 : from).matchAll(/^\s+(?:-([A-Za-z]), )?--([a-z0-9-]+)/gm)) {
      if (m[1]) flags.add(`-${m[1]}`);
      flags.add(`--${m[2]}`);
    }
    return flags;
  };
  const problems = [];
  for (const file of files) {
    const md = fs.readFileSync(path.join(repo, file), 'utf8');
    const snippets = [];
    for (const [, body] of md.matchAll(/^```[^\n]*\n([\s\S]*?)^```/gm)) snippets.push(...body.split('\n'));
    const prose = md.replace(/^```[^\n]*\n[\s\S]*?^```/gm, '');
    for (const [, code] of prose.matchAll(/`([^`\n]+)`/g)) snippets.push(code);
    for (const snippet of snippets) {
      for (let part of snippet.split(/&&|\|\||;|\||\$\(/)) {
        part = part.trim().replace(/^\$ /, '');
        if (!/^differently\s/.test(part)) continue;
        const tokens = part.replace(/\s#.*$/, '').split(/\s+/).slice(1);
        let at = [];
        let i = 0;
        for (; i < tokens.length && helpOf.has([...at, tokens[i]].join(' ')); i++) at = [...at, tokens[i]];
        const text = helpOf.get(at.join(' '));
        const command = ['differently', ...at].join(' ');
        const next = tokens[i];
        // A command with subcommands takes no other word unless its usage
        // names an argument, such as [FIX] or NAME.
        const usage = text.split(/^Usage:\n/m)[1]?.split('\n\n')[0] ?? '';
        const takesArgs = /\s\[?[A-Z][A-Z_]*\b/.test(usage);
        if (next && /^[a-z][a-z-]*$/.test(next) && subcommandsOf(text).length && !takesArgs) {
          problems.push(`${file}: \`${part}\`: ${command} has no command ${next}`);
          continue;
        }
        const flags = flagsOf(text);
        const rest = tokens.slice(i);
        const end = rest.indexOf('--');
        for (const token of end < 0 ? rest : rest.slice(0, end)) {
          const flag = token.match(/^(--?[A-Za-z][A-Za-z0-9-]*)/)?.[1];
          if (flag && !flags.has(flag)) problems.push(`${file}: \`${part}\`: ${command} has no flag ${flag}`);
        }
      }
    }
  }
  if (problems.length) throw new Error(`commands the CLI does not have:\n  ${problems.join('\n  ')}`);
}

// copySkills serves each folder of ../skills at /skills/<name>/, after
// checking its SKILL.md against the Agent Skills specification: YAML
// frontmatter with a name of 1 to 64 lower-case letters, digits and single
// hyphens that matches the folder, a description of 1 to 1024 characters, and
// a compatibility of at most 500 when given.
function copySkills() {
  const from = path.join(repo, 'skills');
  const to = path.join(pub, 'skills');
  fs.rmSync(to, { recursive: true, force: true });
  for (const name of fs.readdirSync(from)) {
    const dir = path.join(from, name);
    if (!fs.statSync(dir).isDirectory()) continue;
    const skill = fs.readFileSync(path.join(dir, 'SKILL.md'), 'utf8');
    const front = skill.match(/^---\n([\s\S]*?)\n---\n/);
    if (!front) throw new Error(`skills/${name}/SKILL.md has no YAML frontmatter`);
    const meta = YAML.parse(front[1]);
    const fail = (why) => {
      throw new Error(`skills/${name}/SKILL.md: ${why} (https://agentskills.io/specification)`);
    };
    if (meta.name !== name) fail(`name must be the folder's name, ${name}`);
    if (!/^[a-z0-9]+(-[a-z0-9]+)*$/.test(name) || name.length > 64) fail('name must be 1 to 64 lower-case letters, digits and single hyphens');
    if (typeof meta.description !== 'string' || !meta.description.trim() || meta.description.length > 1024) fail('description must be 1 to 1024 characters');
    if (meta.compatibility !== undefined && (typeof meta.compatibility !== 'string' || meta.compatibility.length > 500)) fail('compatibility must be at most 500 characters');
    if (skill.split('\n').length > 500) fail('keep SKILL.md under 500 lines');
    fs.cpSync(dir, path.join(to, name), { recursive: true });
  }
}

function cliPage(sections) {
  const lines = [
    '---',
    'title: CLI reference',
    'description: Every differently command, generated from the CLI help output.',
    '---',
    '',
    `Generated from the help output of [\`cmd/differently\`](${GITHUB}/tree/${BRANCH}/cmd/differently). The [quickstart](${BASE}/docs/guides/quickstart/) installs it; from a checkout, \`make build\` puts it in \`bin/differently\`.`,
    '',
    'Configuration comes from flags, then `DIFFERENTLY_URL`, `DIFFERENTLY_API_KEY` and `DIFFERENTLY_PROJECT`, then the file written by `differently login` (and by `differently admin org create`, which saves the first project as the default for that server). Against a local `--dev` server the CLI picks up the operator token from `~/.differently/dev/token`.',
    '',
  ];
  for (const [args, text] of sections) {
    lines.push(`${'#'.repeat(Math.min(2 + Math.max(args.length - 1, 0), 4))} ${['differently', ...args].join(' ')}`, '', '```text', text.trimEnd(), '```', '');
  }
  return lines.join('\n');
}
