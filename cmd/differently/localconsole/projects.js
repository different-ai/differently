import { hasScope } from "/dashboard/navigation.js";
import { showDeployment } from "./deployment-overview.js";
import { el, glyph, json } from "./local-dom.js";
import { activityLabel, placementProvider, runningByProject } from "./project-activity.js";

const projectLink = id => "#projects?" + new URLSearchParams({project:id});
function link(label, href, cls) {
  const a = el("a", label, cls);
  a.href = href;
  return a;
}

function createProject(status) {
  const button = el("button", "New project", "project-primary");
  button.type = "button";
  button.onclick = async () => {
    const dialog = el("dialog", "", "project-dialog");
    dialog.setAttribute("aria-labelledby", "new-project-title");
    const title = el("h2", "New project");
    title.id = "new-project-title";
    const form = el("form");
    const input = el("input");
    Object.assign(input, {required:true, autofocus:true, pattern:/.*\S.*/.source, title:"Enter a project name."});
    const label = el("label", "Project name");
    label.append(input);
    const submit = el("button", "Create project", "project-primary");
    submit.type = "submit";
    const cancel = el("button", "Cancel");
    cancel.type = "button";
    cancel.onclick = () => dialog.close();
    const actions = el("div", "", "project-toolbar");
    actions.append(cancel, submit);
    const message = el("p");
    message.setAttribute("role", "status");
    form.append(label, message, actions);
    dialog.append(title, form);
    document.body.append(dialog);
    dialog.addEventListener("close", () => dialog.remove(), {once:true});
    dialog.showModal();
    let org, saving = false;
    dialog.oncancel = event => { if (saving) event.preventDefault(); };
    if (status.operator) {
      submit.disabled = true;
      try {
        const {items} = await json("/v1/admin/organizations");
        if (!dialog.open) return;
        if (!items.length) {
          message.append("A project needs an organization. ", link("Create an organization", "/dashboard/#organizations"));
          return;
        }
        org = el("select");
        for (const item of items) org.add(new Option(item.name, item.id));
        if (items.length > 1) {
          const owner = el("label", "Organization");
          owner.append(org); label.after(owner);
        }
        submit.disabled = false;
      } catch { message.textContent = "Could not load organizations. Close and reopen to try again."; }
    }
    form.onsubmit = async event => {
      event.preventDefault();
      if (submit.disabled) return;
      saving = submit.disabled = cancel.disabled = true;
      try {
        const project = await json("/v1/projects", {method:"POST", headers:{"Content-Type":"application/json"}, body:JSON.stringify({name:input.value.trim(), orgId:org?.value})});
        dialog.close();
        location.hash = projectLink(project.id);
      } catch {
        message.textContent = "Could not create this project. Check your connection and try again.";
        saving = submit.disabled = cancel.disabled = false;
      }
    };
  };
  return button;
}

function accessMessage(panel, status) {
  panel.replaceChildren(el("p", status.reachable ? "Sign in to your Differently server to see projects." : "Server unavailable. Projects could not be checked."));
  if (status.reachable) {
    const help = el("details");
    help.append(el("summary","How to sign in"), el("p","Run differently login in your terminal, then restart differently console."));
    panel.append(help);
  }
}

export async function activityFor(status, id) {
  if (!hasScope(status.scopes || [], "sandboxes:read")) return null;
  try { return await runningByProject(json, id, status.pools || []); } catch { return null; }
}

function projectDirectory(projects, activity) {
  const list = el("div", "", "project-cards");
  for (const project of projects) {
    const card = link("", projectLink(project.id), "choice-card");
    const running = activity?.get(project.id);
    card.append(glyph("folder"), el("strong", project.name), el("small", activityLabel(running, activity !== null)));
    list.append(card);
  }
  return list;
}

function projectChoices(status, project) {
  const block = el("section");
  const cards = el("div", "", "project-cards");
  const scope = {project:project.id, installation:status.installation};
  function choice(icon, label, detail, href) {
    const card = href ? link("", href, "choice-card") : el("div", "", "choice-card");
    card.append(glyph(icon), el("strong", label), el("small", detail));
    cards.append(card);
  }
  const canLaunch = ["sandboxes:read","sandboxes:write"].every(scope => hasScope(status.scopes || [], scope));
  const hasPool = Boolean(status.poolProblem) || !status.pools || status.pools.length > 0;
  const launch = "#launch?" + new URLSearchParams({project:project.id});
  choice("box", "Run a sandbox", canLaunch ? (hasPool ? "Choose a pool and launch a sandbox." : "Set up a provider for sandbox capacity.") : "Requires sandbox read and write access.",
    canLaunch ? (hasPool ? launch : "/install.html?" + new URLSearchParams({...scope, intent:"sandboxes"})) : "");
  const planner = preset => status.installation ? "/environment.html?" + new URLSearchParams({...scope, preset}) : "";
  choice("monitor", "Self-host OpenWork", status.installation ? "OpenWork server, MySQL, and Redis." : "Server identity unavailable.", planner("openwork"));
  choice("server", "Custom environment", status.installation ? "Choose your database and cache." : "Server identity unavailable.", planner("custom"));
  block.append(el("h3", "What would you like to do?"), cards);
  return block;
}

async function showSavedPlans(panel, status, id) {
  if (!status.installation) return;
  try {
    const plans = await json("/local/projects/" + encodeURIComponent(id) + "/environments?" + new URLSearchParams({installation:status.installation}));
    if (!plans.length) return;
    const list = el("ul", "", "project-list");
    for (const plan of plans) {
      const item = el("li");
      const query = new URLSearchParams({project:id, installation:status.installation, plan:plan.name});
      item.append(link(plan.name, "/environment.html?" + query));
      list.append(item);
    }
    panel.append(el("h3", "Saved plans"), list);
  } catch { panel.append(el("p", "Saved plans unavailable. Refresh to try again.")); }
}

async function showProjects(panel, status) {
  if (!status.authenticated) return accessMessage(panel, status);
  try {
    const [{items}, activity] = await Promise.all([json("/v1/projects"), activityFor(status)]);
    const projects = items.sort((a,b) =>
      (activity?.get(b.id)?.count || 0) - (activity?.get(a.id)?.count || 0) || a.name.localeCompare(b.name) || a.id.localeCompare(b.id));
    panel.replaceChildren(projects.length ? projectDirectory(projects, activity) : el("p","No projects to show."));
    if (panel.isConnected && !status.projectId && hasScope(status.scopes || [], "projects:write")) {
      document.getElementById("project-actions").replaceChildren(createProject(status));
    }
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
  try {
    const [project, activity] = await Promise.all([json("/v1/projects/" + encodeURIComponent(id)), activityFor(status, id)]);
    if (!panel.isConnected) return;
    const heading = document.getElementById("projects-title");
    heading.textContent = project.name;
    if (document.activeElement === document.body) heading.focus();
    panel.append(el("p", activityLabel(activity?.get(id), activity !== null)));
    panel.append(projectChoices(status, project));
    const plans = el("section");
    panel.append(plans);
    void showSavedPlans(plans, status, id);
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
  document.getElementById("project-actions").replaceChildren();
  const id = query.get("project");
  document.getElementById("all-projects").hidden = !id;
  document.getElementById("projects-title").textContent = id ? "Project" : "Projects";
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
  const directory = el("section");
  content.append(directory);
  try { await showProjects(directory, await json("/local/server")); }
  catch { directory.textContent = "Could not load projects. Refresh to try again."; }
  const current = el("details"), deployment = el("div");
  current.append(el("summary", "Deployment on this machine"), deployment);
  content.append(current);
  current.ontoggle = () => { if (current.open && !deployment.hasChildNodes()) void showDeployment(deployment); };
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
}
