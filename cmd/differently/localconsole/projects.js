import { hasScope } from "/dashboard/navigation.js";
import { showDeployment } from "./deployment-overview.js";
import { el, json } from "./local-dom.js";
import { placementProvider, runningByProject } from "./project-activity.js";

const projectLink = id => "#projects?" + new URLSearchParams({project:id});
function link(label, href, cls) {
  const a = el("a", label, cls);
  a.href = href;
  return a;
}

function createProject(status) {
  const details = el("details");
  const toggle = el("summary", "Create a project");
  details.append(toggle);
  let loading = false;
  details.addEventListener("toggle", async () => {
    if (!details.open || loading || details.querySelector("form")) return;
    loading = true;
    const form = el("form");
    const message = el("p");
    message.setAttribute("role", "status");
    const input = el("input");
    input.required = true;
    input.pattern = ".*\\S.*";
    input.title = "Enter a project name.";
    const label = el("label", "Project name");
    label.append(input);
    let org;
    if (status.operator) {
      try {
        const {items} = await json("/v1/admin/organizations");
        if (!items.length) {
          const link = el("a","Create an organization"); link.href = "/dashboard/#organizations";
          details.append(el("p","Each project belongs to an organization."), link);
          return;
        }
        org = el("select");
        for (const item of items) org.add(new Option(item.name, item.id));
        const label = el("label","Organization"); label.append(org); form.append(label);
      } catch {
        message.textContent = "Could not read organizations. Close and reopen to retry.";
        details.querySelector('[role="status"]')?.remove();
        details.append(message); loading = false; return;
      }
    }
    const submit = el("button","Create project");
    submit.type = "submit";
    form.append(label, submit, message);
    details.querySelector('[role="status"]')?.remove();
    details.append(form);
    form.onsubmit = async event => {
      event.preventDefault();
      if (submit.disabled) return;
      submit.disabled = true;
      try {
        const project = await json("/v1/projects", {method:"POST", headers:{"Content-Type":"application/json"}, body:JSON.stringify({name:input.value.trim(), orgId:org?.value})});
        location.hash = projectLink(project.id);
      } catch { message.textContent = "Could not create the project. Check your connection and organization."; submit.disabled = false; }
    };
  });
  return details;
}

function accessMessage(panel, status) {
  panel.replaceChildren(el("p", status.reachable ? "Sign in to your Differently server to see projects." : "Server unavailable. Projects could not be checked."));
  if (status.reachable) {
    const help = el("details");
    help.append(el("summary","How to sign in"), el("p","Run differently login in your terminal, then restart differently console."));
    panel.append(help);
  }
}

function activityLabel(activity, available) {
  if (!available) return "Sandbox activity unavailable";
  if (!activity) return "No running sandboxes";
  const count = activity.count === 1 ? "1 running sandbox" : activity.count + " running sandboxes";
  return count + " · " + [...activity.providers].sort().join(", ");
}

async function activityFor(status, id) {
  if (!hasScope(status.scopes || [], "sandboxes:read")) return null;
  try { return await runningByProject(json, id, status.pools || []); } catch { return null; }
}

function projectDirectory(projects, activity) {
  const table = el("table", "", "project-table");
  const header = table.createTHead().insertRow();
  for (const title of ["Project", "Running sandboxes", "Providers in use"]) {
    const cell = el("th", title); cell.scope = "col"; header.append(cell);
  }
  const body = table.createTBody();
  for (const project of projects) {
    const row = body.insertRow();
    row.insertCell().append(link(project.name, projectLink(project.id)));
    const running = activity?.get(project.id);
    const count = row.insertCell();
    count.textContent = activity ? String(running?.count || 0) : "Unknown";
    const providers = row.insertCell();
    providers.textContent = activity ? running ? [...running.providers].sort().join(", ") : "None running" : "Unavailable";
  }
  return table;
}

async function showProjects(panel, status) {
  if (!status.authenticated) return accessMessage(panel, status);
  try {
    const [{items}, activity] = await Promise.all([json("/v1/projects"), activityFor(status)]);
    const projects = items.sort((a,b) =>
      (activity?.get(b.id)?.count || 0) - (activity?.get(a.id)?.count || 0) || a.name.localeCompare(b.name) || a.id.localeCompare(b.id));
    panel.replaceChildren(projects.length ? projectDirectory(projects, activity) : el("p","No runtime projects visible to this key."));
    if (!status.projectId && hasScope(status.scopes || [], "projects:write")) panel.append(createProject(status));
  } catch { panel.replaceChildren(el("p","Project list unavailable. Refresh to try again.")); }
}

function projectSandboxes(project, pools) {
  const poolByName = new Map(pools.map(p => [p.pool, p]));
  const details = el("details", "", "project-sandboxes");
  details.append(el("summary", "View sandboxes"));
  const list = el("ul", "", "project-list");
  const message = el("p");
  message.setAttribute("role","status");
  const more = el("button","Show more");
  more.hidden = true;
  details.append(message, list, more);
  const query = new URLSearchParams({projectId:project.id, limit:"25"});
  let started = false;
  async function load() {
    started = true; more.disabled = true;
    message.textContent = "Reading sandboxes…";
    try {
      const {items, nextCursor} = await json("/v1/sandboxes?" + query);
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
  more.onclick = load;
  return details;
}

function projectUsage(project) {
  const details = el("details");
  details.append(el("summary","Check project usage"));
  const result = el("div");
  details.append(result);
  details.ontoggle = async () => {
    if (!details.open) return;
    result.textContent = "Reading project usage…";
    try {
      const data = await json("/v1/quotas?" + new URLSearchParams({orgId:project.orgId, projectId:project.id}));
      if (data.projectId !== project.id || !data.projectUsage) throw new Error();
      const facts = el("dl","","facts");
      for (const [label, field, limit] of [["Active sandboxes","activeSandboxes","maxActiveSandboxes"],["vCPUs","cpu","maxCPU"],["Memory (MiB)","memoryMiB","maxMemoryMiB"]]) {
        const used = data.projectUsage[field], max = data.projectQuota?.[limit];
        facts.append(el("dt", label), el("dd", Number.isFinite(used) ? String(used) + (max > 0 ? " of " + max : "") : "Unavailable"));
      }
      result.replaceChildren(facts);
    } catch { result.textContent = "Project usage unavailable. Reopen to retry."; }
  };
  return details;
}

async function showProject(panel, status, id, view) {
  panel.append(link("← All projects", "#projects"));
  try {
    const [project, activity] = await Promise.all([json("/v1/projects/" + encodeURIComponent(id)), activityFor(status, id)]);
    const heading = el("h2", project.name);
    panel.append(heading, el("p", activityLabel(activity?.get(id), activity !== null)));
    const scopes = status.scopes || [];
    if (hasScope(scopes, "sandboxes:read")) {
      const sandboxes = projectSandboxes(project, status.pools || []);
      panel.append(sandboxes);
      sandboxes.open = view === "sandboxes";
    }
    if (hasScope(scopes,"usage:read")) panel.append(projectUsage(project));
    const details = el("details");
    details.append(el("summary", "Project details"), el("p","Project ID · " + project.id));
    const limit = project.quota?.maxActiveSandboxes;
    if (limit > 0) details.append(el("p","Project limit · " + limit + " active sandboxes"));
    panel.append(details);
  } catch { panel.append(el("p","Could not open this project. Check which projects are visible to your key.")); }
}

export async function openProjects(panel, query) {
  // Each navigation gets its own panel, including when Back is used mid-read.
  const content = el("div", "Reading projects…", "project-content");
  panel.replaceChildren(content);
  const id = query.get("project");
  if (id) {
    try {
      const status = await json("/local/server");
      if (!status.authenticated) return accessMessage(content, status);
      content.replaceChildren();
      await showProject(content, status, id, query.get("view"));
    } catch { content.textContent = "Could not read this runtime project."; }
    return;
  }
  content.replaceChildren();
  const current = el("section");
  content.append(current);
  const overview = showDeployment(current);
  try {
    const state = await json("/local/installation");
    const opened = state.pinned || state.installation?.installation.file;
    const recent = (state.recent || []).filter(p => p.file !== opened);
    if (!state.pinned && recent.length) {
      const setups = el("details");
      setups.append(el("summary", "Other deployment setups (" + recent.length + ")"));
      const list = el("ul", "", "project-list");
      for (const setup of recent) {
        const item = el("li");
        const open = el("button", setup.file);
        open.onclick = async () => {
          open.disabled = true;
          try {
            await json("/local/installation/open", {method:"POST", headers:{"Content-Type":"application/json"}, body:JSON.stringify({dir:setup.file})});
            await openProjects(panel, new URLSearchParams());
          } catch { item.append(el("p","Could not open this setup file.")); open.disabled = false; }
        };
        item.append(open); list.append(item);
      }
      setups.append(list); content.append(setups);
    }
  } catch { content.append(el("p","Recent deployment setups unavailable.")); }
  const tenants = el("details"), directory = el("div");
  tenants.append(el("summary","Runtime projects"), directory);
  tenants.addEventListener("toggle", async () => {
    if (!tenants.open || directory.hasChildNodes()) return;
    directory.append(el("p","Reading runtime projects…"));
    try { await showProjects(directory, await json("/local/server")); }
    catch { directory.textContent = "Could not read runtime projects."; }
  });
  content.append(tenants);
  await overview;
}
