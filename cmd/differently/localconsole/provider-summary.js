import { hasScope } from "/dashboard/navigation.js";

function el(tag, text, cls) {
  const node = document.createElement(tag);
  if (text) node.textContent = text;
  if (cls) node.className = cls;
  return node;
}
async function json(path, options) {
  const response = await fetch(path, options);
  if (!response.ok) throw new Error("Could not read this information.");
  return response.json();
}

function releaseDetails(file, r) {
  const details = el("details", "", "ds-service");
  const title = el("summary");
  title.append(el("i", "", "ds-caret"), el("strong", r.name), el("span", r.namespace, "ds-role"));
  const body = el("div", "", "release-details");
  body.append(el("p", (r.components || []).filter(Boolean).join(" · ")));
  const state = el("p");
  state.setAttribute("role", "status");
  const refresh = el("button", "Check cluster status");
  async function check() {
    refresh.disabled = true;
    state.textContent = "Checking the cluster…";
    try {
      const result = await json("/local/environment/service-status?" + new URLSearchParams({file, release:r.name, namespace:r.namespace, source:r.source || ""}));
      state.textContent = "Helm release · " + result.state;
      for (const w of result.workloads || []) state.append(el("span", w.name + " · " + w.ready + " of " + w.desired + " replicas ready"));
      if (result.partial) state.append(el("span", "Workload status is incomplete."));
      else if (!result.workloads?.length) state.append(el("span", "No matching workloads reported."));
    } catch { state.textContent = "Status unavailable. Refresh Summary and check the cluster connection."; }
    finally { refresh.disabled = false; }
  }
  refresh.onclick = check;
  details.addEventListener("toggle", () => { if (details.open && !state.textContent) check(); });
  body.append(el("p", (r.source === "deployment" ? "Installed in this session" : "From the open setup file") + " · " + (r.context || "Unknown context")), state, refresh);
  details.append(title, body);
  return details;
}

const cliNames = {az:"Azure CLI", gcloud:"Google Cloud CLI", aws:"AWS CLI", kubectl:"Kubernetes CLI"};
const cliStates = {verified:"Connected", selected:"Account selected", context:"Context selected", "no-account":"No account selected", "no-context":"No context selected", unknown:"Access unverified", missing:"Not installed"};

async function showConnections(panel) {
  try {
    const rows = await json("/local/connections");
    const installed = rows.filter(r => r.state !== "missing");
    const list = el("ul");
    for (const row of installed) {
      const item = el("li");
      item.append(el("span", cliNames[row.tool]), el("small", cliStates[row.state], row.state === "verified" ? "cli-verified" : ""));
      list.append(item);
    }
    panel.replaceChildren(installed.length ? list : el("p", "No supported cloud or Kubernetes CLIs found."));
    const details = el("details");
    details.append(el("summary", "Connection details"));
    const missing = rows.filter(r => r.state === "missing").map(r => cliNames[r.tool]);
    if (missing.length) details.append(el("p", "Not installed: " + missing.join(", ")));
    if (installed.length) details.append(el("p", "Connected means the CLI confirmed access. A selected account or Kubernetes context comes from local settings."));
    for (const {tool, state} of installed) {
      if (state === "selected" && tool === "gcloud") {
        const check = el("a","Check Google Cloud access"); check.href = "/install.html?cloud=gcp";
        const action = el("p"); action.append(check); details.append(action);
      }
      const platform = {az:"azure", gcloud:"gcp"}[tool];
      if (!["unknown","no-account"].includes(state)) continue;
      if (tool === "aws") {
        details.append(el("p","For an AWS IAM Identity Center profile, run aws sso login in your terminal, then refresh."));
      }
      if (!platform) continue;
      const login = el("button", "Sign in to " + (tool === "az" ? "Azure" : "Google Cloud"));
      login.type = "button";
      login.onclick = async () => {
        login.disabled = true;
        try {
          await json("/local/install/login/" + platform, {method:"POST", headers:{"Content-Type":"application/json"}, body:"{}"});
          login.replaceWith(el("p","Finish signing in, then refresh Summary."));
        } catch { login.disabled = false; login.textContent = "Retry sign-in to " + cliNames[tool]; }
      };
      const action = el("p"); action.append(login); details.append(action);
    }
    const machine = el("a","Inspect this machine"); machine.href = "/#machine";
    details.append(machine);
    panel.append(details);
  } catch { panel.replaceChildren(el("p","Could not check local CLIs. Refresh to try again.")); }
}

function createProject(panel, status) {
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
        await json("/v1/projects", {method:"POST", headers:{"Content-Type":"application/json"}, body:JSON.stringify({name:input.value.trim(), orgId:org?.value})});
        await showProjects(panel, status);
      } catch { message.textContent = "Could not create the project. Check your connection and organization."; submit.disabled = false; }
    };
  });
  return details;
}

async function showProjects(panel, status) {
  if (!status.authenticated) {
    panel.replaceChildren(el("p", status.reachable ? "Sign in to your Differently server to see projects." : "Server unavailable. Projects could not be checked."));
    if (status.reachable) {
      const help = el("details"); help.append(el("summary","How to sign in"), el("p","Run differently login in your terminal, then restart differently console.")); panel.append(help);
    }
    return;
  }
  try {
    const {items} = await json("/v1/projects");
    const body = el("div");
    body.append(el("p", items.length ? items.length + (items.length === 1 ? " project" : " projects") + " visible to this key" : "No projects visible to this key."));
    const names = entries => {
      const list = el("ul");
      for (const project of entries) list.append(el("li", project.name));
      return list;
    };
    if (items.length) body.append(names(items.slice(0, 3)));
    if (items.length > 3) {
      const more = el("details"); more.append(el("summary", "Show " + (items.length - 3) + " more"), names(items.slice(3))); body.append(more);
    }
    if (!status.projectId && hasScope(status.scopes || [], "projects:write")) body.append(createProject(panel, status));
    panel.replaceChildren(body);
  } catch { panel.replaceChildren(el("p","Project list unavailable. Refresh to try again.")); }
}

export const localPanels = {connections:showConnections, projects:showProjects, services:showServices};

async function showServices(panel) {
  const [inventory, deployment] = await Promise.allSettled([
    json("/local/environment/inventory"), json("/local/install/deployment"),
  ]);
  if (!panel.isConnected) return;
  const {current, latest} = deployment.value || {};
  if (latest) {
    const row = el("div", "", "deployment-handoff");
    const open = el("button", "View deployed provider");
    open.onclick = async () => {
      open.disabled = true;
      try {
        const result = await json("/local/install/open-deployment", {method:"POST"});
        const url = new URL(result.url);
        url.searchParams.set("wizard", "summary");
        location.assign(url.href);
      } catch { row.append(el("p","Could not connect to the deployment. Open provider setup to retry.")); open.disabled = false; }
    };
    row.append(el("strong", latest.name + " · deployment completed"), open);
    panel.before(row);
  }
  if (current) panel.append(el("h2","Deployment configuration"), el("p", [current.name, current.host, current.runtime, current.storage].filter(Boolean).join(" · ")));
  const v = inventory.value;
  if (v?.targets?.length) {
    panel.append(el("h2","Configured cloud targets"));
    for (const target of v.targets) panel.append(el("p",target));
    const inspect = el("a","Inspect cloud resources"); inspect.href = "/#cloud"; panel.append(inspect);
  }
  if (v && !v.releases.length) return;
  panel.append(el("h2", "Environment services"));
  if (inventory.status === "rejected") panel.append(el("p","The open setup file could not be read."));
  else if (inventory.value.releases.length) {
    panel.append(el("p", "Open a release to check its cluster.", "ds-caption"));
    const rows = el("div", "", "ds-services");
    rows.append(...v.releases.map(r => releaseDetails(v.file,r)));
    panel.append(rows);
  }
  const plan = el("a", inventory.value?.releases.length ? "Open environment planner" : "Configure database, cache or application");
  plan.href = "/environment.html";
  panel.append(plan);
}
