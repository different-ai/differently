import { activityFor } from "./projects.js";
import { activityLabel } from "./project-activity.js";
import { el, glyph, json } from "./local-dom.js";
import { showDeployment } from "./deployment-overview.js";

const cliNames = {az:"Azure CLI", gcloud:"Google Cloud CLI", aws:"AWS CLI", kubectl:"Kubernetes CLI"};
const cliStates = {verified:"Connected", selected:"Account selected", context:"Context selected", "no-account":"No account selected", "no-context":"No context selected", unknown:"Access unverified", missing:"Not installed"};

async function showConnections(panel) {
  try {
    const rows = await json("/local/connections");
    const installed = rows.filter(r => r.state !== "missing");
    const list = el("ul");
    for (const row of installed) {
      const item = el("li");
      const brand = el("img");
      brand.src = "/" + ({az:"azure", gcloud:"gcp", aws:"aws", kubectl:"kubernetes"}[row.tool]) + ".png";
      brand.alt = ""; brand.width = brand.height = 20;
      item.append(brand, el("span", cliNames[row.tool]), el("small", cliStates[row.state], row.state === "verified" ? "cli-verified" : ""));
      list.append(item);
    }
    panel.replaceChildren(installed.length ? list : el("p", "No cloud or Kubernetes CLIs detected."));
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

async function showProjects(panel, status) {
  const body = el("div", "", "workspace-projects");
  panel.replaceChildren(body);
  try {
    const [{items}, activity] = await Promise.all([json("/v1/projects"), activityFor(status)]);
    items.sort((a, b) => (activity?.get(b.id)?.count || 0) - (activity?.get(a.id)?.count || 0) || a.name.localeCompare(b.name));
    const count = el("strong", String(items.length), "workspace-count");
    body.append(count, el("span", items.length === 1 ? "visible project" : "visible projects"));
    for (const project of items.slice(0, 3)) {
      const item = el("a");
      item.href = "/#projects?" + new URLSearchParams({project:project.id});
      item.append(glyph("folder"), el("span", project.name));
      item.append(el("small", activityLabel(activity?.get(project.id), activity !== null)));
      body.append(item);
    }
  } catch { body.append(el("p", "Project list unavailable.")); }
  const all = el("a", "View projects"); all.href = "/#projects"; body.append(all);
}
export const localPanels = {projects:showProjects, connections:showConnections, deployment:showDeployment, handoff:showHandoff};

async function showHandoff(panel) {
  const body = el("div");
  panel.replaceChildren(body);
  let latest;
  try { ({latest} = await json("/local/install/deployment")); } catch { return; }
  if (!body.isConnected) return;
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
    body.append(row);
  }
}
