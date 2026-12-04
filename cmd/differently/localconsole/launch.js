// The CLI supplies the same fields, placement review and handoff as the terminal wizard.
import { paths, projectPath } from "./routes.js";

function element(tag, text, className) {
  const node = document.createElement(tag);
  if (text !== undefined) node.textContent = text;
  if (className) node.className = className;
  return node;
}

async function request(path, body, headers = {}) {
  const res = await fetch(path, body === undefined ? {} : {
    method: "POST", headers: {"Content-Type": "application/json", ...headers}, body: JSON.stringify(body),
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw Object.assign(new Error(data.error?.message || res.statusText), {status: res.status});
  return data;
}

export function launchWizard(root, project) {
  const panel = root.querySelector(".launch-panel");
  const steps = [...root.querySelectorAll(".launch-steps li")];
  let catalog, draft = {}, review, attempt, sandboxID;
  let opened = false, completed = false;
  const button = (label, action, primary = false) => {
    const b = element("button", label, primary ? "primary" : "");
    b.type = "button";
    b.addEventListener("click", action);
    return b;
  };
  const anchor = (label, url) => {
    const a = element("a", label);
    a.href = url;
    return a;
  };
  function page(step, title) {
    steps.forEach((li, index) => {
      if (index === step) li.setAttribute("aria-current", "step");
      else li.removeAttribute("aria-current");
    });
    const heading = element("h2", title);
    heading.tabIndex = -1;
    panel.replaceChildren(heading);
    if (!root.hidden) heading.focus();
  }
  // Save only the reviewed request and its replay key. Provider URLs stay in memory.
  const storageKey = project ? "dly-launch:" + project : "dly-launch";
  const projectPage = project ? projectPath(project) : paths.projects;
  const sandboxPage = project ? projectPath(project, "sandboxes") : "/dashboard/#sandboxes";
  if (project) {
    const back = root.querySelector("a");
    back.href = projectPage;
    back.textContent = "← Back to project";
  }
  function remember() {
    try { sessionStorage.setItem(storageKey, JSON.stringify({session: catalog.session, attempt, sandboxID, review, draft, completed})); } catch {}
  }
  function restore(fromProject) {
    let saved;
    try { saved = JSON.parse(sessionStorage.getItem(storageKey)); } catch {}
    if (saved?.session !== catalog.session || !saved.attempt || !saved.review) return false;
    if (fromProject && saved.completed) return false;
    ({attempt, sandboxID, review, draft} = saved);
    if (sandboxID) connect();
    else {
      page(2, "Recover this launch");
      panel.append(element("p", "Check the original request using its saved replay key."), button("Retry this request", create));
    }
    return true;
  }
  async function start(restoreTab = false, fromProject = false) {
    opened = true; completed = false;
    draft = {}; review = attempt = sandboxID = undefined;
    page(0, "Reading available environments…");
    try {
      catalog = await request("/local/launch/catalog");
      if (project) {
        const field = catalog.destination.find(f => f.name === "project");
        const selected = field?.choices.find(choice => choice.value === project);
        if (!selected) {
          page(0, "Project unavailable");
          panel.append(anchor("Choose a visible project", paths.projects));
          return;
        }
        field.choices = [selected];
        field.default = selected.value;
      }
      if (restoreTab === true && restore(fromProject)) return;
      try { sessionStorage.removeItem(storageKey); } catch {}
      edit(0);
    } catch (e) {
      page(0, "Connect an execution pool");
      panel.append(element("p", e.message, "error"), element("p", "Check the CLI connection with differently doctor. For a local trial, start differently-server --dev."),
        anchor("Summary", paths.summary), document.createTextNode(" · "), anchor("Setup file", paths["setup-file"]));
      panel.append(button("Check again", start));
    }
  }
  function edit(step) {
    page(step, step === 0 ? "Choose the environment" : "Configure your sandbox");
    const form = element("form");
    const fields = step === 0 ? catalog.destination : catalog.configure[draft.pool];
    const controls = new Map();
    for (const field of fields) {
      const label = element("label", field.label);
      const input = element(field.choices ? "select" : "input");
      if (field.choices) {
        for (const o of field.choices) input.add(new Option(o.label, o.value));
      } else if (field.max) {
        input.type = "number"; input.min = "1"; input.max = String(field.max); input.step = "1";
      }
      input.name = field.name;
      input.id = "launch-" + field.name;
      label.htmlFor = input.id;
      input.value = draft[field.name] ?? (field.default || field.choices?.[0]?.value || "");
      const row = element("div", undefined, "launch-field");
      row.append(label, input);
      if (field.help) {
        const help = element("small", field.help);
        help.id = input.id + "-help";
        input.setAttribute("aria-describedby", help.id);
        row.append(help);
      }
      if (field.desktopOnly) row.dataset.desktop = "";
      controls.set(field.name, input);
      form.append(row);
    }
    function desktopFields() {
      for (const row of form.querySelectorAll("[data-desktop]")) {
        row.hidden = !controls.get("desktop")?.value;
        row.querySelector("input").disabled = row.hidden;
      }
    }
    controls.get("desktop")?.addEventListener("change", desktopFields);
    desktopFields();
    function save() {
      const values = Object.fromEntries(new FormData(form));
      if (step === 0 && values.pool !== draft.pool) draft = {};
      if (step === 1 && !values.desktop) { delete draft.desktopPort; delete draft.desktopPath; }
      Object.assign(draft, values);
    }
    const actions = element("div", undefined, "launch-actions");
    if (step) actions.append(button("Back", () => { save(); edit(0); }));
    const next = element("button", step === 0 ? "Configure sandbox" : "Review launch", "primary");
    next.type = "submit";
    actions.append(next);
    form.append(actions);
    form.addEventListener("submit", async event => {
      event.preventDefault(); save();
      if (step === 0) { edit(1); return; }
      page(2, "Checking placement…");
      try {
        review = await request("/local/launch/review", draft);
        showReview();
      } catch (e) {
        page(2, "Placement preview unavailable");
        panel.append(element("p", e.message, "error"), button("Back to configuration", () => edit(1)));
      }
    });
    panel.append(form);
  }
  function showReview() {
    page(2, "Review one sandbox");
    const facts = element("dl", undefined, "facts");
    for (const f of review.facts) facts.append(element("dt", f.label), element("dd", f.value));
    panel.append(facts, element("p", review.outcome, review.accepted ? "notice" : "error"));
    const actions = element("div", undefined, "launch-actions");
    actions.append(button("Back", () => edit(1)));
    if (review.accepted) actions.append(button("Start sandbox", () => {
      attempt = crypto.randomUUID();
      remember();
      create();
    }, true));
    panel.append(actions);
  }
  async function create() {
    page(3, "Requesting sandbox…");
    try {
      const sb = await request("/v1/sandboxes", review.request, {"Idempotency-Key": attempt});
      sandboxID = sb.id;
      remember();
    } catch (e) {
      page(2, "Could not confirm the launch");
      panel.append(element("p", e.message, "error"), button("Retry this request", create));
      if (e.status >= 400 && e.status < 500) panel.append(button("Edit configuration", () => edit(1)));
      return;
    }
    await connect();
  }
  async function connect() {
    page(3, "Connecting to sandbox");
    const id = element("code", sandboxID);
    const status = element("p", "Checking status…");
    status.setAttribute("role", "status");
    panel.append(id, status);
    try {
      const deadline = Date.now() + 300000;
      while (true) {
        const r = await request("/local/launch/connect/" + encodeURIComponent(sandboxID), review.ports || []);
        if (!root.isConnected) return;
        const sb = r.sandbox;
        status.textContent = [sb.status, sb.pool, sb.region, sb.statusReason].filter(Boolean).join(" · ");
        if (sb.status === "running") {
          completed = true; remember();
          panel.querySelector("h2").textContent = "Sandbox running";
          for (const l of r.links || []) {
            if (l.error) panel.append(element("p", l.label + " · " + l.error, "error"));
            else if (l.kind === "websocket") {
              panel.append(element("h3", l.label), element("p", "Connect your VNC-over-WebSocket client to this address."), element("code", l.url, "launch-endpoint"));
            } else {
              const link = anchor("Open " + l.label, l.url);
              link.rel = "noopener noreferrer"; link.target = "_blank";
              const row = element("p"); row.append(link); panel.append(row);
            }
          }
          if (r.links?.some(l => l.error)) panel.append(button("Retry access links", connect));
          if (r.prompt) {
            const prompt = element("textarea");
            prompt.readOnly = true; prompt.value = r.prompt; prompt.id = "launch-prompt";
            const label = element("label", "Agent prompt"); label.htmlFor = prompt.id;
            const copy = button("Copy agent prompt", async () => {
              try { await navigator.clipboard.writeText(prompt.value); copy.textContent = "Copied"; }
              catch { prompt.focus(); prompt.select(); copy.textContent = "Selected for copying"; }
            });
            panel.append(label, prompt, copy);
          }
          break;
        }
        if (!["queued", "provisioning"].includes(sb.status)) {
          completed = true; remember();
          panel.querySelector("h2").textContent = "Sandbox " + sb.status;
          break;
        }
        if (Date.now() >= deadline) {
          panel.append(button("Check this sandbox again", connect));
          break;
        }
        await new Promise(resolve => setTimeout(resolve, 1500));
      }
      const actions = element("div", undefined, "launch-actions");
      actions.append(anchor("View sandboxes", sandboxPage), button("Launch another", start));
      panel.append(actions);
    } catch (e) {
      status.textContent = e.message;
      panel.append(button("Reconnect to this sandbox", connect), anchor("View sandboxes", sandboxPage));
    }
  }
  return {open(fromProject) {
    if (!opened) start(true, fromProject);
    else if (fromProject && completed) start();
  }};
}
