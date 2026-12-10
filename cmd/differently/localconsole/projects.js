// Projects, and one project: what it runs now, the plans saved for it and the
// one next action each plan has.
import { hasScope } from "/dashboard/navigation.js";
import { button, iconMark, link, planCard, setupHref } from "./cards.js";
import { canCreate, firstProject, looseFiles, projectGrid, readProjects, serverMessage } from "./home.js";
import { el, json } from "./local-dom.js";
import { activityLabel, looseStacks, placementProvider, runningByProject } from "./project-activity.js";
import { environmentLine, othersNotice, projectPanels, projectTabs } from "./project-page.js";
import { visit } from "./routes.js";

// The ways to start, in the words project setup uses: the templates first.
export const starts = [
  ["openwork", "Self-host OpenWork", "Deploys the OpenWork web app and API with a MySQL database, an optional Redis cache and sandboxes for its jobs.", "app"],
  ["android", "Android sandboxes", "Creates a cluster with the sandbox runtime, sized for Android emulators that open in the browser.", "sandboxes"],
  ["omarchy", "Omarchy sandboxes", "Creates a cluster with the sandbox runtime, sized for Arch Linux desktops with Hyprland.", "sandboxes"],
  ["sandboxes", "Run sandboxes", "Starts a sandbox on capacity you already have, or sets up a provider when the project needs capacity.", "sandboxes"],
  ["custom", "Custom environment", "Choose individual services, such as a database or cache, for your own application.", "database"],
];

function sandboxList(project, pools) {
  const poolByName = new Map(pools.map(p => [p.pool, p]));
  const details = el("details", "", "project-sandboxes");
  details.append(el("summary", "Sandboxes"));
  const list = el("ul", "", "project-list");
  const message = el("p");
  message.setAttribute("role", "status");
  const more = button("Show more", () => load(), "btn btn-small");
  more.hidden = true;
  details.append(message, list, more);
  const query = new URLSearchParams({ projectId: project.id, limit: "25" });
  let started = false;
  async function load() {
    started = true; more.disabled = true;
    message.textContent = "Reading sandboxes…";
    try {
      const { items, nextCursor } = await json("/v1/sandboxes?" + query);
      for (const sb of items.filter(sb => sb.projectId === project.id)) {
        const row = el("li");
        row.append(el("strong", sb.id), el("small", [sb.status, sb.adapter && placementProvider(sb, poolByName.get(sb.pool)), sb.pool, sb.region].filter(Boolean).join(" · ")));
        list.append(row);
      }
      message.textContent = list.childElementCount ? "" : "No sandboxes in this project.";
      more.hidden = !nextCursor;
      more.textContent = "Show more";
      if (nextCursor) query.set("cursor", nextCursor);
    } catch {
      message.textContent = "Could not read this project's sandboxes.";
      more.hidden = false; more.textContent = "Retry";
    } finally { more.disabled = false; }
  }
  details.ontoggle = () => { if (details.open && !started) load(); };
  return details;
}

function projectDetails(project, scopes) {
  const details = el("details");
  details.append(el("summary", "Project details"));
  const facts = el("dl", "", "facts");
  facts.append(el("dt", "Project ID"), el("dd", project.id));
  const limit = project.quota?.maxActiveSandboxes;
  if (limit > 0) facts.append(el("dt", "Limit"), el("dd", limit + " active sandboxes"));
  details.append(facts);
  if (!hasScope(scopes, "usage:read")) return details;
  let read = false;
  details.ontoggle = async () => {
    if (!details.open || read) return;
    read = true;
    try {
      const data = await json("/v1/quotas?" + new URLSearchParams({ orgId: project.orgId, projectId: project.id }));
      if (data.projectId !== project.id || !data.projectUsage) throw new Error();
      for (const [label, field, cap] of [["Active sandboxes", "activeSandboxes", "maxActiveSandboxes"], ["vCPUs", "cpu", "maxCPU"], ["Memory (MiB)", "memoryMiB", "maxMemoryMiB"]]) {
        const used = data.projectUsage[field], max = data.projectQuota?.[cap];
        facts.append(el("dt", label), el("dd", Number.isFinite(used) ? String(used) + (max > 0 ? " of " + max : "") : "Unavailable"));
      }
    } catch { read = false; details.append(el("p", "Project usage could not be read. Reopen this to try again.")); }
  };
  return details;
}

// The same choices project setup opens on, for a project with nothing in it.
function startChoices(project) {
  const box = el("div", "", "empty-card");
  box.append(el("h3", "Nothing in this project yet"), el("p", "Choose how to start. You review everything before anything is created."));
  const grid = el("div", "", "choice-grid");
  for (const [id, title, text, glyph] of starts) {
    const choice = link("", setupHref(project.id, { start: id }), "choice-card");
    choice.append(iconMark(glyph), el("strong", title), el("small", text));
    grid.append(choice);
  }
  box.append(grid);
  return box;
}

// The page follows the project while it is open: it asks again every ten
// seconds, every two while an update runs, and draws again only when
// something it shows changed.
const busy = page => page?.run?.state === "running" || page?.status?.deployment === "in-progress";
const shown = page => JSON.stringify([page.environment?.line, page.environment?.locked, page.status?.headline, page.status?.latest, page.status?.running,
  page.status?.revisions?.length, page.pending, page.run && [page.run.state, page.run.steps.map(x => x.state)], page.activity?.length, page.components?.map(c => c.state)]);

function follow(root, id, first, ctx, checked) {
  let last = shown(first), timer = 0;
  const say = at => { checked.textContent = at ? "Checked " + new Date(at).toLocaleTimeString([], { hour: "numeric", minute: "2-digit", second: "2-digit" }) : "Couldn't check just now"; };
  say(first.status?.at);
  async function tick() {
    clearTimeout(timer);
    if (!root.isConnected) return;
    const next = await json("/local/projects/page?" + new URLSearchParams({ project: id })).catch(() => null);
    if (!root.isConnected) return;
    say(next?.status?.at);
    if (next?.status && shown(next) !== last) {
      last = shown(next);
      // Configuration keeps its editor open: only what the update would do is redrawn.
      if (ctx.view === "configuration") ctx.changed?.(next);
      else { ctx.redraw(true); return; }
    }
    timer = setTimeout(tick, busy(next) ? 2000 : 10000);
  }
  timer = setTimeout(tick, busy(first) ? 2000 : 10000);
  return tick;
}

async function showProject(root, server, id, query, redraw) {
  root.append(link("Back to Projects", "/projects", "ph-back"));
  let project, activity, saved, page;
  const scopes = server.scopes || [];
  const view = query.get("view") || "";
  try {
    [project, activity, saved, page] = await Promise.all([
      json("/v1/projects/" + encodeURIComponent(id)),
      hasScope(scopes, "sandboxes:read") ? runningByProject(json, id, server.pools || []).catch(() => null) : null,
      json("/local/projects/plans").catch(() => ({ plans: [] })),
      json("/local/projects/page?" + new URLSearchParams({ project: id })).catch(() => null),
    ]);
  } catch {
    root.append(el("p", "Couldn't open this project. Check which projects are visible to your key.", "ph-note"));
    return;
  }
  const running = activity?.get(id);
  const head = el("div", "", "ph-head");
  const title = el("div");
  title.append(el("h1", project.name));
  if (page?.environment) title.append(environmentLine(page));
  title.append(el("p", activityLabel(running, activity !== null)));
  const actions = el("div", "", "ph-actions");
  head.append(title, actions);
  root.append(head);

  const plans = saved.plans.filter(p => p.owned && p.project.projectId === id);
  const plan = page?.environment && plans.find(p => p.name === page.environment.name);
  if (plan && page.status) {
    const ctx = { project: id, view: projectTabs.some(([tab]) => tab === view) ? view : "", query, plan, redraw, go: visit };
    const checked = el("small", "", "pp-checked");
    const check = button("Check now", () => tick(), "btn btn-small");
    actions.append(checked, check);
    const others = othersNotice(page, project, visit);
    if (others) root.append(others);
    root.append(el("p", page.summary, "pp-summary"), ...projectPanels(page, ctx));
    const tick = follow(root, id, page, ctx, checked);
    // Sandboxes and the project's own details sit under Overview.
    if (ctx.view) return;
  } else {
    // A project starts with its environment: from a template, or without one.
    const section = el("section", "", "ph-section");
    section.dataset.section = "plans";
    // A plan this page cannot describe still gets its card.
    for (const other of plans) {
      const card = planCard(other);
      section.append(card);
      card.observe();
    }
    if (!plans.length && !running) section.append(startChoices(project));
    if (section.hasChildNodes()) root.append(section);
  }

  const more = el("section", "", "ph-section");
  if (hasScope(scopes, "sandboxes:read")) {
    const sandboxes = sandboxList(project, server.pools || []);
    sandboxes.open = view === "sandboxes";
    more.append(sandboxes);
  }
  more.append(projectDetails(project, scopes));
  root.append(more);
}

// quiet draws a project again in place: what is shown stays until the new
// page is ready, with the same scroll and the same sections open.
export async function openProjects(section, query, quiet) {
  // Each navigation gets its own panel, including when Back is used mid-read.
  const root = el("div", "", "ph");
  root.setAttribute("aria-live", "polite");
  const old = quiet && section.firstElementChild;
  if (!old) section.replaceChildren(root);
  const id = query.get("project");
  let server;
  try { server = await json("/local/server"); } catch { server = null; }
  if (!(old || root).isConnected) return;
  if (id) {
    if (!server?.authenticated) {
      root.append(link("Back to Projects", "/projects", "ph-back"), serverMessage(server));
      return;
    }
    await showProject(root, server, id, query, again => openProjects(section, query, again));
    if (old) {
      if (!old.isConnected) return;
      const open = [...old.querySelectorAll("details")].map(d => d.open);
      const fresh = [...root.querySelectorAll("details")];
      if (fresh.length === open.length) fresh.forEach((d, i) => { d.open = open[i]; });
      const y = window.scrollY;
      section.replaceChildren(root);
      window.scrollTo(0, y);
    }
    return;
  }
  const head = el("div", "", "ph-head");
  const actions = el("div", "", "ph-actions");
  actions.append(button("Refresh", () => openProjects(section, query)));
  if (canCreate(server)) actions.append(link("New project", setupHref(), "btn-primary"));
  head.append(el("h1", "Projects"), actions);
  root.append(head);
  let read = { loose: [], setupFiles: [] };
  if (!server?.authenticated) {
    root.append(serverMessage(server));
    try { const saved = await json("/local/projects/plans"); read = { loose: saved.plans, setupFiles: saved.setupFiles }; } catch { /* Listed when it can be read. */ }
  } else {
    try {
      read = await readProjects(server);
      // With no project but applications in setup files, those are listed
      // below and New project stays in the header: nothing invites a first
      // project as if the machine held nothing.
      const list = el("section", "", "ph-section");
      if (read.projects.length) list.append(projectGrid(read));
      else if (!looseStacks(read)) list.append(firstProject(server));
      if (list.hasChildNodes()) root.append(list);
    } catch { root.append(el("p", "Couldn't read projects. Refresh to try again.", "ph-note")); }
  }
  const loose = looseFiles(read);
  if (loose) root.append(loose);
}
