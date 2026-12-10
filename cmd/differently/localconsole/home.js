// Summary answers two questions on open: what am I connected to, and what do
// I already have. Each part reads on its own, so one provider that does not
// answer never keeps a project from opening.
import { hasScope } from "/dashboard/navigation.js";
import { mountLocalSummary } from "/dashboard/summary.js";
import { button, connectionReading, link, mark, post, projectHref, providerNames, planHref, setupHref, setupSteps, status } from "./cards.js";
import { showDeployment } from "./deployment-overview.js";
import { el, json } from "./local-dom.js";
import { changing, runningByProject, summaryLead } from "./project-activity.js";
import { paths, visit } from "./routes.js";

const clouds = [["gcp", "gcloud"], ["azure", "az"], ["aws", "aws"], ["kubernetes", "kubectl"]];
const runtimes = ["opensandbox", "daytona", "freestyle"];
// A check the person asked for holds for this visit; the time is shown with it.
const checked = new Map();

function connectionRow(provider) {
  const row = el("li", "", "conn");
  row.dataset.provider = provider;
  const copy = el("div", "", "conn-copy");
  const state = el("span");
  copy.append(el("strong", providerNames[provider]), state);
  const action = el("span");
  const panel = el("div", "", "conn-steps");
  panel.hidden = true;
  row.append(mark(provider), copy, action, panel);
  // steps is the checklist under the row, when it is open.
  row.show = (tone, text, control, steps) => {
    state.replaceChildren(status(tone, text));
    action.replaceChildren(...(control ? [control] : []));
    row.dataset.state = tone;
    panel.replaceChildren(...(steps ? [steps] : []));
    panel.hidden = !steps;
    row.toggleAttribute("data-open", Boolean(steps));
  };
  row.show("wait", "Checking…");
  return row;
}

// seen is the answer to a check the person asked for, with the steps it
// found; base is what the machine's settings say without asking the provider.
function showCloud(row, provider, base, seen) {
  const reading = connectionReading(provider, seen ? seen.state : base);
  const small = "btn btn-small";
  async function check() {
    row.show("wait", "Checking access…");
    try {
      const result = await post("/local/connections/check", { provider });
      // The steps stay open after a check: each says what was found.
      const answer = { state: result.state, steps: result.steps, open: true, at: new Date().toLocaleTimeString([], { hour: "numeric", minute: "2-digit" }) };
      checked.set(provider, answer);
      showCloud(row, provider, base, answer);
    } catch { row.show("warn", "Couldn't verify access", button("Check access", check, small)); }
  }
  let control;
  if (seen?.steps) {
    control = button(seen.open ? "Hide steps" : "View setup steps", () => { seen.open = !seen.open; showCloud(row, provider, base, seen); }, small);
    control.setAttribute("aria-expanded", String(seen.open));
  } else if (reading.action === "check") control = button("Check access", check, small);
  else if (reading.action) control = button("View setup steps", check, small);
  const text = reading.text + (seen?.state === "verified" ? " · checked " + seen.at : "");
  row.show(reading.tone, text, control, seen?.steps && seen.open ? setupSteps(provider, seen.steps, check) : undefined);
  return check;
}

function showRuntime(row, provider, server) {
  if (!server?.reachable) return row.show("idle", "Not checked, because the Differently server is not answering.");
  if (!server.authenticated) return row.show("idle", "Not checked. Sign in to the Differently server first.");
  if (server.poolProblem) return row.show("warn", "Couldn't verify access");
  const pools = (server.pools || []).filter(p => p.adapter === provider);
  if (!pools.length) {
    return row.show("idle", "Not set up", provider === "devhost" ? undefined : link("Set up", "/local/provider/setup?provider=" + provider, "btn btn-small"));
  }
  const healthy = pools.filter(p => p.health === "healthy").length;
  const count = pools.length === 1 ? "1 pool" : pools.length + " pools";
  if (healthy === pools.length) return row.show("good", "Connected · " + count);
  row.show("warn", healthy ? `${healthy} of ${count} healthy` : "Couldn't verify access · " + count, link("View pools", "/dashboard/#pools", "btn btn-small"));
}

function connections(server) {
  let wanted = new URLSearchParams(location.search).get("steps");
  const list = el("ul", "", "conn-list");
  const rows = new Map();
  for (const [provider] of clouds) rows.set(provider, connectionRow(provider));
  for (const provider of runtimes) rows.set(provider, connectionRow(provider));
  list.append(...rows.values());
  json("/local/connections").then(found => {
    for (const [provider, tool] of clouds) {
      const base = found.find(c => c.tool === tool)?.state || "unknown";
      // A local setting that changed since a check that found access makes it stale.
      if (checked.get(provider)?.state === "verified" && !["selected", "context", "verified"].includes(base)) checked.delete(provider);
      const check = showCloud(rows.get(provider), provider, base, checked.get(provider));
      // A link from another page asks for one provider's steps.
      if (wanted === provider && !checked.has(provider)) { wanted = undefined; check(); }
    }
  }).catch(() => {
    for (const [provider] of clouds) rows.get(provider).show("warn", "Couldn't check this machine's CLIs");
  });
  server.then(s => {
    for (const provider of runtimes) showRuntime(rows.get(provider), provider, s);
    // The runtime on this machine is listed only when the server has one.
    if ((s?.pools || []).some(p => p.adapter === "devhost")) {
      const row = connectionRow("devhost");
      list.append(row);
      showRuntime(row, "devhost", s);
    }
  });
  return list;
}

// Running sandboxes name their provider in words; a project card shows its mark.
const markOf = { Daytona: "daytona", Freestyle: "freestyle", OpenSandbox: "opensandbox", "Local runtime": "devhost", AWS: "aws", "Microsoft Azure": "azure", "Google Cloud": "gcp" };
const providerMark = name => markOf[name.replace(" (OpenSandbox)", "")];

export function projectCard(project, activity, plans) {
  const card = link("", projectHref(project.id), "project-card");
  card.dataset.project = project.id;
  const marks = el("span", "", "marks");
  const lines = el("ul");
  const seen = new Set();
  const addMark = id => { if (id && !seen.has(id)) { seen.add(id); marks.append(mark(id, true)); } };
  const running = activity?.get(project.id);
  if (running) {
    const providers = [...running.providers].sort();
    providers.forEach(name => addMark(providerMark(name)));
    lines.append(el("li", (running.count === 1 ? "1 running sandbox" : running.count + " running sandboxes") + " · " + providers.map(p => p.replace(" (OpenSandbox)", "")).join(", ")));
  }
  // What the plans take to run, in a line: their services and their compute.
  const where = plan => plan.cloud ? providerNames[plan.cloud] : "Existing cluster";
  const needs = [...new Set(plans.flatMap(plan => (plan.outline?.parts || []).filter(p => !p.off && p.id !== "sandboxes").map(p => p.id === "service" || p.id === "compute" && p.title === "Compute" ? p.state : p.title)))];
  plans.forEach(plan => addMark(plan.cloud || "kubernetes"));
  if (plans.length === 1) {
    lines.append(el("li", `${{ custom: "Custom", notes: "Notes example" }[plans[0].preset] || "OpenWork"} plan saved · ${where(plans[0])} selected`));
  } else if (plans.length) {
    lines.append(el("li", `${plans.length} plans saved · ${[...new Set(plans.map(where))].join(", ")}`));
  }
  if (needs.length) lines.append(el("li", needs.join(" · ")));
  if (!lines.childElementCount) lines.append(el("li", activity ? "Nothing here yet" : "No saved plans. Sandbox activity could not be read."));
  const top = el("div", "", "project-card-top");
  top.append(el("h3", project.name), marks);
  card.append(top, lines);
  return card;
}

export function serverMessage(server) {
  const box = el("div", "", "empty-card");
  if (!server?.reachable) {
    box.append(el("h3", "Your Differently server isn't answering"),
      el("p", "Projects are kept on the server" + (server?.url ? " at " + server.url : "") + ". Start it, then refresh. Connections above are checked on this machine and don't need it."));
    const how = el("details");
    how.append(el("summary", "How to start a local server"), el("pre", "differently-server --dev"));
    box.append(how);
  } else {
    box.append(el("h3", "Sign in to see your projects"), el("p", "The server answered, but this console has no key it accepts."));
    const how = el("details");
    how.append(el("summary", "How to sign in"), el("pre", "differently login"), el("p", "Then restart differently console."));
    box.append(how);
  }
  return box;
}

export const canCreate = server => Boolean(server?.authenticated) && !server.projectId && hasScope(server.scopes || [], "projects:write");

export function firstProject(server) {
  const box = el("div", "", "empty-card");
  box.append(el("h3", "Create your first project"), el("p", "Differently deploys your applications and places your agents' sandboxes on infrastructure you control. A project holds one of them, and nothing is created until you have reviewed its plan."));
  if (canCreate(server)) box.append(link("New project", setupHref(), "btn-primary"));
  else box.append(el("p", "This key can't create projects. Ask an administrator for one, or sign in with a key that can."));
  return box;
}

export async function readProjects(server) {
  const [{ items }, activity, saved] = await Promise.all([
    json("/v1/projects"),
    hasScope(server.scopes || [], "sandboxes:read") ? runningByProject(json, undefined, server.pools || []).catch(() => null) : null,
    json("/local/projects/plans").catch(() => ({ plans: [], setupFiles: [] })),
  ]);
  const projects = items.sort((a, b) => (activity?.get(b.id)?.count || 0) - (activity?.get(a.id)?.count || 0) || a.name.localeCompare(b.name) || a.id.localeCompare(b.id));
  const known = new Set(projects.map(p => p.id));
  const owned = plan => plan.owned && known.has(plan.project.projectId);
  return { projects, activity, plans: saved.plans.filter(owned), loose: saved.plans.filter(p => !owned(p)), setupFiles: saved.setupFiles };
}

export function projectGrid({ projects, activity, plans }) {
  const grid = el("ul", "", "project-grid");
  for (const project of projects) {
    const item = el("li");
    item.append(projectCard(project, activity, plans.filter(p => p.project.projectId === project.id)));
    grid.append(item);
  }
  return grid;
}

const clock = at => new Date(at).toLocaleTimeString([], { hour: "numeric", minute: "2-digit", second: "2-digit" });

// followStates reads what runs of each stack of a setup file, now and again
// while the list is on the page: every ten seconds, every two while one is
// changing. The server only reads (console_setup_files.go).
function followStates(item, file, draw) {
  let timer = 0;
  async function tick() {
    clearTimeout(timer);
    let read = null;
    try { read = await json("/local/projects/setup-file-status?" + new URLSearchParams({ file })); } catch { /* Said below. */ }
    if (!item.isConnected) return;
    draw(read);
    timer = setTimeout(tick, read?.stacks?.some(changing) ? 2000 : 10000);
  }
  tick();
}

// setupFileStacks lists a setup file's stacks, each with its state: the dot
// and words a project's status uses, and the version that runs when it was
// read.
function setupFileStacks(item, file) {
  const folder = file.file.split(/[\\/]/).at(-2) || file.file;
  const list = el("ul", "", "setup-stacks");
  list.setAttribute("aria-label", "Applications in " + folder);
  const rows = new Map();
  for (const s of file.stacks) {
    const row = el("li"), state = el("span", "", "setup-stack-state");
    row.dataset.stack = s.name;
    state.append(status("wait", "Checking…"));
    row.append(mark(s.cloud || "kubernetes", true), el("strong", s.name), state, el("small", s.where || "", "setup-stack-where"));
    rows.set(s.name, state);
    list.append(row);
  }
  const checked = el("small", "", "setup-checked");
  followStates(item, file.file, read => {
    if (!read) {
      for (const state of rows.values()) state.replaceChildren(status("warn", "Couldn't check just now"));
      checked.textContent = "";
      return;
    }
    for (const s of read.stacks || []) {
      const parts = [status(s.state.tone, s.state.text)];
      if (s.version) parts.push(el("small", "Version " + s.version, "setup-stack-version"));
      rows.get(s.stack)?.replaceChildren(...parts);
    }
    checked.textContent = read.problem || "Checked " + clock(read.at);
  });
  return [list, checked];
}

// Setup files nothing ties to a project stay apart from the projects, each
// with its applications and what runs of them. lead draws them first inside
// Summary's Projects section, while no project holds anything.
export function looseFiles({ loose, setupFiles }, { lead = false } = {}) {
  if (!loose.length && !setupFiles.length) return null;
  const section = el(lead ? "div" : "section", "", lead ? "setup-files-lead" : "ph-section");
  section.dataset.section = "setup-files";
  const head = el("div", "", "ph-section-head");
  head.append(el(lead ? "h3" : "h2", "Setup files on this machine"));
  const list = el("ul", "", "file-list");
  for (const plan of loose) {
    const item = el("li"), copy = el("div");
    copy.append(el("strong", plan.name), el("small", [plan.outline?.title, plan.outline?.where, plan.file].filter(Boolean).join(" · ")));
    item.append(mark(plan.cloud || "kubernetes", true), copy, link("Open plan", planHref(plan), "btn btn-small"));
    list.append(item);
  }
  for (const file of setupFiles) {
    const item = el("li", "", "setup-file"), copy = el("div");
    item.dataset.file = file.file;
    const open = button("Open", async () => {
      open.disabled = true;
      try {
        await post("/local/installation/open", { dir: file.file });
        visit(paths.installation);
      } catch { open.disabled = false; open.textContent = "Try again"; }
    }, "btn btn-small");
    copy.append(el("strong", file.file.split(/[\\/]/).at(-2) || file.file), el("small", file.file));
    if (file.problem) copy.append(status("warn", file.problem));
    else if (file.stacks.length) copy.append(...setupFileStacks(item, file));
    else copy.append(el("small", "Names no applications yet."));
    item.append(copy, open);
    list.append(item);
  }
  const note = lead
    ? "No project holds anything yet. These setup files on this machine name applications, each with its state read from where it runs."
    : "Setup files this machine has opened, with the state of each application in them, read from where it runs. A project shows only the plans saved for it, so these are listed here.";
  section.append(head, el("p", note, "ph-note"), list);
  return section;
}

// The offer of a new project after the applications of setup files, on a
// Summary where no project holds anything yet.
export function nextProject(server) {
  const box = el("div", "", "next-project");
  box.append(el("p", "A project holds an application or sandboxes on the server, and nothing is created until you have reviewed its plan.", "ph-note"));
  if (canCreate(server)) box.append(link("New project", setupHref(), "btn-primary"));
  else box.append(el("p", "This key can't create projects. Ask an administrator for one, or sign in with a key that can.", "ph-note"));
  return box;
}

async function showHandoff(panel) {
  panel.replaceChildren();
  let latest;
  try { ({ latest } = await json("/local/install/deployment")); } catch { return; }
  if (!panel.isConnected || !latest) return;
  const row = el("div", "", "deployment-handoff");
  const open = button("View deployed provider", async () => {
    open.disabled = true;
    try {
      location.assign((await json("/local/install/open-deployment", { method: "POST" })).url);
    } catch { row.append(el("p", "Could not connect to the deployment. Open provider setup to retry.")); open.disabled = false; }
  });
  row.append(el("strong", latest.name + " · deployment completed"), open);
  panel.replaceChildren(row);
}

// describe turns the server's status into the reading the capacity section draws.
export function mountHome(root, describe) {
  root.replaceChildren();
  root.className = "ph";
  const head = el("div", "", "ph-head");
  const actions = el("div", "", "ph-actions");
  const create = link("New project", setupHref(), "btn-primary");
  create.hidden = true;
  const refreshButton = button("Refresh", () => refresh());
  actions.append(refreshButton, create);
  head.append(el("h1", "Summary"), actions);

  const conn = el("section", "", "ph-section");
  conn.dataset.section = "connections";
  const connHead = el("div", "", "ph-section-head");
  connHead.append(el("h2", "Connections"));
  const connBody = el("div");
  conn.append(connHead, connBody);

  const proj = el("section", "", "ph-section");
  proj.dataset.section = "projects";
  const projHead = el("div", "", "ph-section-head");
  projHead.append(el("h2", "Projects"));
  const projBody = el("div");
  projBody.setAttribute("aria-live", "polite");
  proj.append(projHead, projBody);
  const files = el("div");

  const details = el("details", "", "server-details");
  const summary = el("summary");
  const serverBody = el("div");
  serverBody.id = "summary-body";
  details.append(summary, serverBody);
  root.append(head, conn, proj, files, details);
  let server;
  const readServer = mountLocalSummary(serverBody, async () => {
    const s = await server;
    if (!s) throw new Error("no reading");
    return describe({ ...s });
  }, { deployment: showDeployment, handoff: showHandoff });

  let run = 0;
  async function refresh() {
    const current = ++run;
    refreshButton.disabled = true;
    summary.replaceChildren(el("strong", "Server and capacity"), " · checking…");
    projBody.replaceChildren(el("p", "Reading projects…", "ph-note"));
    server = json("/local/server").catch(() => null);
    connBody.replaceChildren(connections(server));
    readServer();
    const s = await server;
    if (current !== run) return;
    summary.replaceChildren(el("strong", "Server and capacity"), " · " + (!s?.reachable ? "server not answering" : !s.authenticated ? "not signed in" : "server answering"));
    create.hidden = !canCreate(s);
    let read = { loose: [], setupFiles: [] };
    let lead = "";
    if (!s?.authenticated) {
      projBody.replaceChildren(serverMessage(s));
      try { const saved = await json("/local/projects/plans"); read = { loose: saved.plans, setupFiles: saved.setupFiles }; } catch { /* Listed when it can be read. */ }
    } else {
      try {
        read = await readProjects(s);
        if (current !== run) return;
        lead = summaryLead(read);
        if (lead === "applications") {
          // No project holds anything, but setup files on this machine name
          // applications: they come first, the offer of a new project after
          // them, and then any project the server starts with.
          projBody.replaceChildren(looseFiles(read, { lead: true }), nextProject(s), ...(read.projects.length ? [projectGrid(read)] : []));
          create.hidden = true;
        } else {
          // The invitation stays until a project holds something, and carries the button while it shows.
          const first = lead === "first";
          projBody.replaceChildren(...(first ? [firstProject(s)] : []), ...(read.projects.length ? [projectGrid(read)] : []));
          if (first) create.hidden = true;
        }
      } catch {
        projBody.replaceChildren(el("p", "Couldn't read projects. Refresh to try again.", "ph-note"));
      }
    }
    if (current !== run) return;
    const loose = lead === "applications" ? null : looseFiles(read);
    files.replaceChildren(...(loose ? [loose] : []));
    refreshButton.disabled = false;
  }
  refresh();
  return refresh;
}
