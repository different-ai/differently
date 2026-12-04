// Projects, and one project: what it runs now, the plans saved for it and the
// one next action each plan has.
import { hasScope } from "/dashboard/navigation.js";
import { button, iconMark, link, planCard, setupHref } from "./cards.js";
import { canCreate, firstProject, looseFiles, projectGrid, readProjects, serverMessage } from "./home.js";
import { el, json } from "./local-dom.js";
import { placementProvider, runningByProject } from "./project-activity.js";

// The three ways to start, in the words project setup uses.
export const starts = [
  ["sandboxes", "Run sandboxes", "Run a sandbox on available capacity, or set up a provider if this project needs capacity.", "sandboxes"],
  ["openwork", "Self-host OpenWork", "Start with an editable preset for an OpenWork server and its supporting services.", "app"],
  ["custom", "Custom environment", "Choose individual services, such as a database or cache, for your own application.", "database"],
];

function activityLine(activity, known) {
  if (!known) return "Sandbox activity unavailable";
  if (!activity) return "No running sandboxes";
  const count = activity.count === 1 ? "1 running sandbox" : activity.count + " running sandboxes";
  return count + " · " + [...activity.providers].sort().join(", ");
}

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
      message.textContent = "Could not read this project’s sandboxes.";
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
    } catch { read = false; details.append(el("p", "Project usage unavailable. Reopen to retry.")); }
  };
  return details;
}

// The same three choices project setup opens on, for a project with nothing in it.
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

async function showProject(root, server, id, view) {
  root.append(link("← Projects", "#projects", "ph-back"));
  let project, activity, saved;
  const scopes = server.scopes || [];
  try {
    [project, activity, saved] = await Promise.all([
      json("/v1/projects/" + encodeURIComponent(id)),
      hasScope(scopes, "sandboxes:read") ? runningByProject(json, id, server.pools || []).catch(() => null) : null,
      json("/local/projects/plans").catch(() => ({ plans: [] })),
    ]);
  } catch {
    root.append(el("p", "Couldn’t open this project. Check which projects are visible to your key.", "ph-note"));
    return;
  }
  const running = activity?.get(id);
  const head = el("div", "", "ph-head");
  const title = el("div");
  title.append(el("h1", project.name), el("p", activityLine(running, activity !== null)));
  head.append(title, link("Add to project", setupHref(id), "btn-primary"));
  root.append(head);

  const plans = saved.plans.filter(p => p.owned && p.project.id === id);
  const section = el("section", "", "ph-section");
  section.dataset.section = "plans";
  if (plans.length) {
    const sectionHead = el("div", "", "ph-section-head");
    sectionHead.append(el("h2", plans.length === 1 ? "Saved plan" : "Saved plans"));
    section.append(sectionHead);
    for (const plan of plans) {
      const card = planCard(plan);
      section.append(card);
      card.observe();
    }
  } else if (!running) {
    section.append(startChoices(project));
  }
  if (section.hasChildNodes()) root.append(section);

  const more = el("section", "", "ph-section");
  if (hasScope(scopes, "sandboxes:read")) {
    const sandboxes = sandboxList(project, server.pools || []);
    sandboxes.open = view === "sandboxes";
    more.append(sandboxes);
  }
  more.append(projectDetails(project, scopes));
  root.append(more);
}

export async function openProjects(section, query) {
  // Each navigation gets its own panel, including when Back is used mid-read.
  const root = el("div", "", "ph");
  root.setAttribute("aria-live", "polite");
  section.replaceChildren(root);
  const id = query.get("project");
  let server;
  try { server = await json("/local/server"); } catch { server = null; }
  if (!root.isConnected) return;
  if (id) {
    if (!server?.authenticated) {
      root.append(link("← Projects", "#projects", "ph-back"), serverMessage(server));
      return;
    }
    await showProject(root, server, id, query.get("view"));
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
      const list = el("section", "", "ph-section");
      list.append(read.projects.length ? projectGrid(read) : firstProject(server));
      root.append(list);
    } catch { root.append(el("p", "Couldn’t read projects. Refresh to try again.", "ph-note")); }
  }
  const loose = looseFiles(read);
  if (loose) root.append(loose);
}
