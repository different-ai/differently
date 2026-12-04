import { withUsage } from "/dashboard/summary.js";
import { createNavigation } from "/dashboard/navigation.js";
import { launchWizard } from "./launch.js";
import { cloudAdmin } from "./cloud.js";
import { installationPage } from "./installation.js";
import { openProjects } from "./projects.js";
import { mountHome } from "./home.js";
import { mountStartTour, tourDismissed } from "./tour.js";
import { stacksPage } from "./stacks.js";
import { fromHash, onVisit, paths, screen, visit } from "./routes.js";
import { registerScreenTools } from "/dashboard/webmcp.js";

registerScreenTools(document, "Local console");
const navigation = createNavigation(true);
let page, shown;
const $ = (s) => document.querySelector(s);
const esc = (v) => String(v ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);

function table(cols, rows) {
  return `<div class="scroll"><table><tr>${cols.map((c) => `<th>${esc(c)}</th>`).join("")}</tr>${rows.map((r) => `<tr>${r.map((v) => `<td>${v}</td>`).join("")}</tr>`).join("")}</table></div>`;
}
async function get(path) {
  const res = await fetch(path);
  if (!res.ok) throw new Error((await res.text()).trim() || res.statusText);
  return res.json();
}
// next is a guide's address, or a command to copy.
function nextStep(next) {
  const m = /^(.*?)\s*\(?(https?:\/\/[^\s)]+)\)?\s*$/.exec(next);
  if (!m) return `<code>${esc(next)}</code>`;
  const link = `<a href="${esc(m[2])}" target="_blank" rel="noreferrer">${esc(m[2].replace(/^https?:\/\//, ""))}</a>`;
  return m[1] ? `<code>${esc(m[1])}</code> · ${link}` : link;
}

async function machine() {
  window.renderToolPrerequisites?.($("#prerequisites"), { onChange: machine });
  let d;
  try { d = await get("/local/discover"); } catch (e) { $("#tools").innerHTML = `<p class="error">${esc(e.message)}</p>`; return; }
  $("#tools").innerHTML = table(["Tool", "Version", "Pointed at"], d.tools.map((t) => t.installed
    ? [`<code>${esc(t.name)}</code>`, esc(t.version || "—"), [esc(t.pointedAt || ""), t.note ? `<span class="warn">${esc(t.note)}</span>` : ""].filter(Boolean).join(" · ") || "—"]
    : [`<code>${esc(t.name)}</code>`, "—", "<span class='off'>not installed</span>"]));
  $("#found").innerHTML = d.found.length
    ? table(["Found", "Name", "Detail", "Seen by"], d.found.map((f) => [esc(f.kind), `<code>${esc(f.name)}</code>`, esc(f.detail || "—"), `<code>${esc(f.tool)}</code>`]))
    : "<p class='tag'>These tools reported no cluster, runtime or local Docker host.</p>";
  $("#possible").innerHTML = `<ol class="possible">${d.possible.map((p) => `<li><strong>${esc(p.what)}</strong><div class="why">${esc(p.why)}</div><div>${nextStep(p.next)}</div></li>`).join("")}</ol>`;
  const commands = d.commands || [];
  $("#commands").textContent = commands.join("\n");
  $("#commands-box").hidden = !commands.length;
}

const ACTS = { create: ["create", "+ create"], change: ["change", "~ change"], delete: ["delete", "- delete"], blocked: ["blocked", "cannot apply"], extra: ["extra", "not in the file"] };
function planTable(changes) {
  return `<div class="scroll"><table class="plan"><tr><th>What</th><th>Kind</th><th>Name</th><th>Details</th></tr>${changes.map((c) => {
    const [cls, label] = ACTS[c.action] || ["", c.action];
    const details = c.action === "extra" ? "" : `<ul>${(c.details || []).map((d) => `<li>${esc(d)}</li>`).join("")}</ul>`;
    return `<tr><td class="act ${cls}">${esc(label)}</td><td>${esc(c.kind)}</td><td><code>${esc(c.name)}</code></td><td>${details}</td></tr>`;
  }).join("")}</table></div>`;
}
function showSetup(s, note) {
  const box = $("#setup");
  const file = `<code>${esc(s.file)}</code>`;
  if (!s.file && !s.problem) {
    box.innerHTML = `<div class="notice"><strong>No installation is open.</strong> <a href="/settings/installation">Open a setup file or start an installation</a> to compare its <code>differently.yaml</code> with the server.</div>`;
    return;
  }
  if (!s.exists && !s.problem) {
    box.innerHTML = `<div class="notice"><strong>No setup file here.</strong> ${file} does not exist.</div>
      <p><a href="/settings/installation">Open or create a setup file</a></p>`;
    return;
  }
  if (s.problem) {
    box.innerHTML = `<p class="tag">${file}</p><div class="notice"><strong>It could not be compared.</strong> ${esc(s.problem)}</div>`;
    return;
  }
  const rows = s.changes.length ? planTable(s.changes) : "";
  const can = s.toApply > 0 && s.blocked === 0;
  const button = s.toApply > 0 || s.blocked > 0
    ? `<p><button id="apply" class="primary" ${can ? "" : "disabled"}>Apply ${s.toApply} change${s.toApply === 1 ? "" : "s"}</button>
       <span class="tag">${s.blocked > 0 ? "Nothing can be applied while something in the file cannot be." : "The same as <code>differently apply</code>. It never deletes: what the file does not name is left alone."}</span></p>`
    : "";
  box.innerHTML = `<p class="tag">${file}</p>${note || ""}${rows}<p>${esc(s.summary)}</p>${button}`;
  const apply = $("#apply");
  if (apply) apply.addEventListener("click", () => applySetup(s.plan));
}
async function setup() {
  try { showSetup(await get("/local/setup")); } catch (e) { $("#setup").innerHTML = `<p class="error">${esc(e.message)}</p>`; }
}
async function applySetup(plan) {
  const apply = $("#apply");
  apply.disabled = true; apply.textContent = "Applying…";
  let out;
  try {
    const res = await fetch("/local/setup/apply", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ plan }) });
    out = await res.json();
  } catch (e) { out = { applied: 0, problem: e.message }; }
  const note = out.problem
    ? `<div class="notice"><strong>${out.applied ? `Applied ${out.applied}, then stopped.` : "Not applied."}</strong> ${esc(out.problem)}</div>`
    : `<div class="notice"><strong>Applied ${out.applied} change${out.applied === 1 ? "" : "s"}.</strong></div>`;
  if (out.setup) showSetup(out.setup, note); else { await setup(); $("#setup").insertAdjacentHTML("afterbegin", note); }
}

function snapshot(s) {
  navigation.update(s.authenticated ? s.scopes || [] : []);
  navigation.select(page);
  if (!s.reachable) s.problem = `No server answered at ${s.url}. For a local trial, start differently-server --dev and refresh.`;
  else if (!s.authenticated && (!s.hasKey || s.problem?.includes("refused"))) s.problem = "Sign in with differently login, then restart differently console to use the saved key.";
  return withUsage(s, () => get("/v1/usage?groupBy=pool"));
}

const startTour = mountStartTour($("#start"));
const launchTemplate = $("#launch").cloneNode(true);
let wizard, wizardProject, home;
function openLaunch(project, fromProject) {
  if (!wizard || wizardProject !== project) {
    const section = launchTemplate.cloneNode(true);
    section.hidden = false;
    $("#launch").replaceWith(section);
    wizardProject = project;
    wizard = launchWizard(section, project);
  }
  wizard.open(fromProject);
}
const cloud = cloudAdmin({ table, esc });
const installations = installationPage({ table, esc });
const stacks = stacksPage({ esc });
// The window's title names the screen; a project's page adds its own name.
function title(name) { document.title = name + " · Differently"; }
function navigate() {
  const pages = { start: "Start here", summary: "Summary", projects: "Projects", launch: "Create sandbox", installation: "Installation", stacks: "Applications", "setup-file": "Setup file", machine: "This machine", cloud: "Cloud resources", "cloud-secrets": "Cloud secrets" };
  // An address from before screens had paths opens its path, once.
  const old = location.pathname === "/" && location.hash && fromHash(location.hash);
  if (old) history.replaceState(null, "", old);
  else if (location.pathname === "/" && !tourDismissed()) history.replaceState(null, "", paths.start);
  const at = screen(location.pathname) || { page: "summary" };
  const previous = page;
  page = at.page;
  // Focus follows a move to another screen, not a redraw of this one.
  const moved = previous && shown !== location.pathname;
  shown = location.pathname;
  const touring = page === "start";
  document.body.classList.toggle("is-touring", touring);
  $(".rail").hidden = touring;
  $("#start-tour").hidden = !touring;
  document.body.classList.remove("console-pending");
  $("#place").dataset.page = page;
  $("#place").textContent = pages[page];
  title(pages[page]);
  for (const id of Object.keys(pages)) {
    $("#" + id).hidden = id !== page;
  }
  if (page !== "cloud-secrets") cloud.clearValue();
  if (touring) {
    startTour();
    return;
  }
  navigation.select(page);
  if (page === "summary") {
    if (home) home(); else home = mountHome($("#summary"), snapshot);
  }
  const focusHeading = () => {
    const heading = $("#" + page + " h1");
    if (heading) { heading.tabIndex = -1; heading.focus(); }
  };
  if (moved && page !== "projects") focusHeading();
  if (page === "setup-file") setup();
  if (page === "installation") installations.open();
  if (page === "stacks") stacks.open();
  if (page === "machine") machine();
  if (page === "projects") {
    const address = location.pathname;
    openProjects($("#projects"), new URLSearchParams(at.project ? { ...Object.fromEntries(new URLSearchParams(location.search)), project: at.project, ...(at.view ? { view: at.view } : {}) } : {})).then(() => {
      if (location.pathname !== address) return;
      const name = at.project && $("#projects h1")?.textContent;
      if (name) title(name);
      // Projects draws its heading once it has read the server.
      if (moved) focusHeading();
    });
  }
  if (page === "launch") openLaunch(at.project || null, previous === "projects");
  if (page === "cloud") cloud.open();
}
$("#export-setup").addEventListener("click", async () => {
  const button = $("#export-setup");
  button.disabled = true;
  try {
    const res = await fetch("/local/setup/export");
    if (!res.ok) throw new Error((await res.text()).trim());
    const url = URL.createObjectURL(await res.blob());
    const a = document.createElement("a");
    a.href = url; a.download = "differently.yaml"; a.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
    $("#export-status").textContent = "Downloaded pools, templates and global placement policy.";
  } catch (error) { $("#export-status").textContent = error.message; }
  finally { button.disabled = false; }
});
$("#generate-helm").addEventListener("click", async () => {
  const button = $("#generate-helm");
  const status = $("#helm-status");
  const file = $("#helm-input").files[0];
  if (!file || file.size > 65536) {
    status.textContent = "Select a pool setup YAML file up to 64 KiB.";
    return;
  }
  button.disabled = true;
  try {
    const res = await fetch("/local/setup/helm-values", {
      method: "POST", headers: { "Content-Type": "application/yaml" }, body: file
    });
    if (!res.ok) throw new Error((await res.text()).trim());
    const url = URL.createObjectURL(await res.blob());
    const a = document.createElement("a");
    a.href = url;
    a.download = "differently-values.yaml";
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
    status.textContent = "Downloaded Helm values. Review runtime connectivity and Secret references before applying.";
  } catch (error) {
    status.textContent = error.message;
  } finally {
    button.disabled = false;
  }
});
$("#refresh-setup").addEventListener("click", setup);
$("#refresh-machine").addEventListener("click", machine);
navigation.update([]);
// A link to another screen of this document draws it without loading again.
document.addEventListener("click", event => {
  if (event.defaultPrevented || event.button || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
  const link = event.target.closest?.("a[href]");
  if (!link || link.target || link.hasAttribute("download")) return;
  const url = new URL(link.href);
  if (url.origin !== location.origin || !screen(url.pathname)) return;
  event.preventDefault();
  visit(url);
});
window.addEventListener("popstate", navigate);
onVisit(navigate);
navigate();
if (page !== "summary" && page !== "start") {
  get("/v1/me").then(me => { navigation.update(me.scopes || []); navigation.select(page); }).catch(() => {});
}
