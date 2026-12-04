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

export async function showEnvironmentSummary(panel) {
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
