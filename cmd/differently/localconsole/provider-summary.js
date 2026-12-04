import { el, json } from "./local-dom.js";
import { showProjects } from "./projects.js";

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
