"use strict";

const byID = (id) => document.getElementById(id);
const state = byID("gallery-state");
const message = byID("gallery-message");
const recommended = byID("recommended");
const result = byID("demo-result");
const progress = byID("demo-progress");
const steps = byID("demo-steps");
const actions = byID("demo-actions");
const projectChoice = byID("demo-project");
let project = "";
let currentID = "";
let poll;
let countdown;
let lastStep = 0;

// A picture for each demo in the default catalog; anything else gets the
// generic one. The hue tints the tile so the cards are told apart at a glance.
const glyphs = {
  "sample-web": ["#2f6fde", '<circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3a14 14 0 0 1 0 18M12 3a14 14 0 0 0 0 18"/>'],
  android: ["#2f9a4c", '<rect x="6.5" y="2.5" width="11" height="19" rx="2.5"/><path d="M11 18.5h2"/>'],
  omarchy: ["#7a5af5", '<rect x="3" y="4" width="18" height="12" rx="2"/><path d="M8 20h8M12 16v4M7 8l2 2-2 2M11 12h3"/>'],
  doom: ["#c8412d", '<path d="M7 8h10a4 4 0 0 1 4 4v1.5a3 3 0 0 1-5.4 1.8L14 13.5h-4l-1.6 1.8A3 3 0 0 1 3 13.5V12a4 4 0 0 1 4-4z"/><path d="M8 10v3M6.5 11.5h3M15.5 11h.01M17.5 12.5h.01"/>'],
  blender: ["#dd7417", '<path d="m12 3 8 4.5v9L12 21l-8-4.5v-9z"/><path d="m4 7.5 8 4.5 8-4.5M12 12v9"/>'],
  openwork: ["#0f8f74", '<path d="M4 7a3 3 0 0 1 3-3h10a3 3 0 0 1 3 3v6a3 3 0 0 1-3 3h-6l-4 4v-4a3 3 0 0 1-3-3z"/><path d="M9 10h6"/>'],
};
const generic = ["#5b6b80", '<rect x="3.5" y="3.5" width="17" height="17" rx="3"/><path d="m10 8.8 5 3.2-5 3.2z"/>'];
const guide = "https://different-ai.github.io/differently/docs/guides/demo-launcher/";

function element(tag, text) {
  const node = document.createElement(tag);
  if (text) node.textContent = text;
  return node;
}

function tile(id, target = element("span")) {
  const [hue, paths] = glyphs[id] || generic;
  target.className = "demo-tile";
  target.setAttribute("aria-hidden", "true");
  target.style.setProperty("--hue", hue);
  target.innerHTML = '<svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">' + paths + "</svg>";
  return target;
}

function pill(label, tone) {
  const node = element("span", label);
  node.className = "ds-pill" + (tone ? " " + tone : "");
  return node;
}

async function call(path = "", body) {
  const response = await fetch("/local/demos" + path,
    body === undefined ? {} : {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
  if (!response.ok) {
    const error = await response.json().catch(() => ({}));
    throw new Error(error.message || "Could not reach the demo launcher.");
  }
  return response;
}

function actionLink(label, url) {
  const target = new URL(url);
  if (target.protocol !== "https:") throw new Error("The demo link requires HTTPS.");
  const link = element("a", label);
  link.href = target.href;
  link.target = "_blank";
  link.rel = "noopener noreferrer";
  return link;
}

function enableLaunch(enabled) {
  projectChoice.disabled = !enabled;
  for (const button of document.querySelectorAll("[data-launch]")) {
    button.disabled = !enabled;
  }
}

// The four steps of a sandbox demo, with the one in progress marked. A
// failure marks the step it stopped at.
const stepNames = ["Placing", "Starting", "Preparing", "Ready"];
function showSteps(reached, failed = false) {
  steps.hidden = reached < 0;
  if (reached >= 0) lastStep = reached;
  steps.replaceChildren(...stepNames.map((name, index) => {
    const item = element("li", name);
    if (index < reached || (index === reached && reached === stepNames.length - 1)) item.className = "done";
    else if (index === reached) item.className = failed ? "failed" : "current";
    if (index === reached) item.setAttribute("aria-current", "step");
    return item;
  }));
}

function remaining(expiresAt) {
  const minutes = Math.round((new Date(expiresAt) - Date.now()) / 60000);
  if (minutes <= 0) return "Expiring now";
  if (minutes < 60) return "Expires in " + minutes + " min";
  const hours = Math.floor(minutes / 60);
  return "Expires in " + hours + " h" + (minutes % 60 ? " " + (minutes % 60) + " min" : "");
}

function fact(label, value) {
  const chip = element("span");
  chip.className = "fact";
  chip.append(element("span", label), document.createTextNode(" " + value));
  return chip;
}

// Takes the place of the card it was launched from until it is closed.
function begin(entry) {
  clearTimeout(poll);
  clearInterval(countdown);
  recommended.hidden = true;
  result.hidden = false;
  tile(entry.demo.id, byID("demo-icon"));
  byID("demo-title").textContent = entry.demo.title;
  byID("demo-description").textContent = entry.demo.description || "";
  byID("observed").replaceChildren();
  actions.replaceChildren();
  byID("demo-title").focus();
}

// A retry after a failed start keeps its idempotency key, so a launch the
// server did accept is not started twice.
function finish(entry, label, key, pool = "") {
  currentID = "";
  enableLaunch(true);
  const again = element("button", label);
  again.className = "primary";
  again.dataset.launch = entry.demo.id;
  again.addEventListener("click", () => launch(entry, pool, key || crypto.randomUUID()));
  const done = element("button", "Done");
  done.addEventListener("click", () => {
    clearInterval(countdown);
    result.hidden = true;
    recommended.hidden = !recommended.childElementCount;
  });
  actions.append(again, done);
}

function render(entry, data) {
  const sandbox = data.sandbox;
  const action = data.action;
  byID("demo-title").textContent = data.title || entry.demo.title;
  const facts = byID("observed");
  facts.replaceChildren();
  actions.replaceChildren();
  clearInterval(countdown);
  if (!sandbox) {
    showSteps(-1);
    progress.textContent = action.instructions || "Continue in the application.";
    actions.append(actionLink(action.label || "Connect", action.url));
    return;
  }
  const status = {
    queued: "Waiting for placement",
    provisioning: "Starting the sandbox",
    running: "Sandbox ready",
    terminated: "Demo stopped",
    terminating: "Stopping the demo",
    failed: "Demo failed",
    expired: "Demo expired",
  };
  const preparing = sandbox.status === "running" && data.phase !== "ready";
  progress.textContent = preparing
    ? "Preparing the workload…"
    : (status[sandbox.status] || sandbox.status) + (sandbox.statusReason ? ". " + sandbox.statusReason : ".");
  const reached = { queued: 0, provisioning: 1, running: preparing ? 2 : 3 }[sandbox.status];
  if (reached !== undefined) showSteps(reached);
  else if (sandbox.status === "failed") showSteps(lastStep, true);
  else showSteps(-1);

  for (const [label, value] of [
    ["Pool", sandbox.pool],
    ["Region", sandbox.region],
    ["Runtime", data.runtimeClass],
    ["Isolation", data.isolation],
  ]) {
    if (value) facts.append(fact(label, value));
  }
  const ended = ["terminated", "failed", "expired"].includes(sandbox.status);
  if (sandbox.expiresAt && !ended) {
    const expiry = element("span", remaining(sandbox.expiresAt));
    expiry.className = "fact expiry";
    expiry.title = "Expires " + new Date(sandbox.expiresAt).toLocaleString();
    facts.append(expiry);
    countdown = setInterval(() => { expiry.textContent = remaining(sandbox.expiresAt); }, 30000);
  }
  if (sandbox.id) {
    const id = element("code", sandbox.id);
    id.className = "sandbox-id";
    id.title = "Sandbox ID";
    facts.append(id);
  }
  if (ended) {
    finish(entry, sandbox.status === "failed" ? "Try again" : "Launch again");
    return;
  }
  if (data.phase === "ready" && action.kind === "browser") {
    renderBrowserAccess(data);
  }
  if (data.phase === "ready" && action.kind === "artifact") {
    const download = element("button", action.label || "Download artifact");
    download.className = "primary";
    download.addEventListener("click", async () => {
      try {
        const link = element("a");
        const body = await (await call("/" + encodeURIComponent(sandbox.id) + "/artifact")).blob();
        link.href = URL.createObjectURL(body);
        link.download = action.path.split("/").at(-1);
        link.click();
        setTimeout(() => URL.revokeObjectURL(link.href), 1000);
      } catch (error) {
        progress.textContent = error.message;
      }
    });
    actions.append(download);
  }
  const stop = element("button", "Stop demo");
  stop.addEventListener("click", async () => {
    clearTimeout(poll);
    stop.disabled = true;
    progress.textContent = "Stopping the demo…";
    try {
      await call("/" + encodeURIComponent(sandbox.id) + "/stop", {});
      render(entry, { ...data, link: null, sandbox: { ...sandbox, status: "terminated", statusReason: "" } });
    } catch (error) {
      progress.textContent = error.message;
      stop.disabled = false;
    }
  });
  actions.append(stop);
}

function renderBrowserAccess(data) {
  const path = "/" + encodeURIComponent(data.sandbox.id);
  if (data.local) {
    const local = element("button", "Open locally");
    local.className = "primary";
    local.addEventListener("click", async () => {
      const tab = window.open("about:blank", "_blank");
      try {
        const { url } = await (await call(path + "/local", {})).json();
        const address = new URL(url);
        if (address.hostname !== "127.0.0.1" || address.protocol !== "http:") {
          throw new Error("Local forwarding requires a loopback address.");
        }
        if (tab) { tab.opener = null; tab.location = address.href; }
        else window.location.assign(address.href);
      } catch (error) {
        if (tab) tab.close();
        progress.textContent = error.message;
      }
    });
    actions.append(local);
  } else {
    actions.append(element("p", "This pool does not support local forwarding."));
  }
  if (!data.publish) return;
  const share = element("details");
  share.append(element("summary", "Publish link"));
  const description = element("p", "Anyone holding the link can open this demo until it expires or you revoke it.");
  const publish = element("button", "Create expiring link");
  const revoke = element("button", "Revoke link");
  const linkArea = element("div");
  revoke.hidden = true;
  publish.addEventListener("click", async () => {
    publish.disabled = true;
    try {
      const link = await (await call(path + "/publish", {})).json();
      const expires = new Date(link.expiresAt).toLocaleString();
      linkArea.replaceChildren(actionLink("Open published demo", link.url), element("p", "Expires " + expires));
      revoke.hidden = false;
    } catch (error) { progress.textContent = error.message; }
    finally { publish.disabled = false; }
  });
  revoke.addEventListener("click", async () => {
    revoke.disabled = true;
    try {
      await call(path + "/revoke", {});
      linkArea.replaceChildren(element("p", "Link revoked."));
      revoke.hidden = true;
    } catch (error) { progress.textContent = error.message; }
    finally { revoke.disabled = false; }
  });
  share.append(description, publish, linkArea, revoke);
  actions.append(share);
}


async function follow(entry, id) {
  try {
    const data = await (await call("/" + encodeURIComponent(id) + "/result", {})).json();
    if (currentID !== id) return;
    render(entry, data);
    if (currentID && (data.sandbox.status !== "running" || data.phase !== "ready")) {
      poll = setTimeout(() => follow(entry, id), 800);
    }
  } catch (error) {
    progress.textContent = error.message;
  }
}

async function launch(entry, pool, key) {
  enableLaunch(false);
  begin(entry);
  lastStep = 0;
  const sandboxDemo = entry.demo.kind !== "integration";
  showSteps(sandboxDemo ? 0 : -1);
  progress.textContent = sandboxDemo ? "Reviewing placement…" : "Preparing the connection…";
  try {
    const data = await (await call("/start", { id: entry.demo.id, pool, key, project })).json();
    if (data.sandbox) currentID = data.sandbox.id;
    render(entry, data);
    if (currentID) follow(entry, currentID);
    else enableLaunch(true);
    if (!data.sandbox) finishIntegration();
  } catch (error) {
    progress.textContent = error.message;
    if (!steps.hidden) showSteps(0, true);
    finish(entry, "Try again", key, pool);
  }
}

function finishIntegration() {
  const done = element("button", "Done");
  done.addEventListener("click", () => {
    result.hidden = true;
    recommended.hidden = !recommended.childElementCount;
  });
  actions.append(done);
}

function card(entry, featured) {
  const demo = entry.demo;
  const article = element("article");
  article.className = "demo-card " + entry.state;
  const head = element("div");
  head.className = "demo-head";
  const text = element("div");
  text.append(element(featured ? "h2" : "h3", demo.title));
  if (featured) text.append(pill("Recommended", "good"));
  else if (entry.state === "ready") text.append(pill("Ready", "good"));
  else if (entry.state === "coming-soon") text.append(pill("Coming soon"));
  else text.append(pill("Unavailable", "warn"));
  head.append(tile(demo.id), text);
  article.append(head);
  if (demo.description) article.append(element("p", demo.description));
  if (entry.state !== "ready") {
    if (entry.state === "unavailable" && entry.reason) {
      const reason = element("p", entry.reason);
      reason.className = "reason";
      article.append(reason);
    }
    const help = element("a", entry.state === "coming-soon" ? "How to enable" : "Check the requirements");
    help.href = guide;
    help.target = "_blank";
    help.rel = "noopener";
    article.append(help);
    return article;
  }
  const pool = element("select");
  pool.add(new Option("Automatic placement", ""));
  if (entry.pools?.length > 1) {
    for (const name of entry.pools) pool.add(new Option(name, name));
    const label = element("label", "Execution pool");
    label.append(pool);
    article.append(label);
  }
  const button = element("button", demo.kind === "integration" ? "Connection instructions" : "Launch demo");
  button.className = featured ? "primary" : "";
  button.dataset.launch = demo.id;
  let key;
  button.addEventListener("click", () => {
    key ??= crypto.randomUUID();
    launch(entry, pool.value, key).then(() => {
      if (currentID) key = undefined;
    });
  });
  article.append(button);
  return article;
}

const order = { ready: 0, unavailable: 1, "coming-soon": 2 };

async function refreshGallery(preferred = "") {
  try {
    const query = preferred ? "?project=" + encodeURIComponent(preferred) : "";
    const page = await (await call(query)).json();
    project = page.project;
    const projects = page.projects ?? [];
    projectChoice.replaceChildren(new Option("Choose a project", ""));
    for (const item of projects) projectChoice.add(new Option(item.name || item.id, item.id));
    projectChoice.value = project;
    byID("demo-project-field").hidden = projects.length < 2;
    const entries = page.demos;
    const available = entries.filter((entry) => entry.state === "ready");
    const first = available.find((entry) => entry.demo.recommended) || available[0];
    recommended.replaceChildren();
    recommended.hidden = !first || !result.hidden;
    state.hidden = !!first;
    byID("gallery-empty").hidden = !!first || !entries.length;
    if (first) {
      recommended.append(card(first, true));
    } else {
      message.textContent = entries.length
        ? "No demo is ready yet. Demos run on your own pools once they are configured and verified for them. You can still launch a sandbox on any pool you have."
        : "This installation offers no demos.";
    }
    const rest = entries.filter((entry) => entry !== first)
      .sort((a, b) => (order[a.state] ?? 3) - (order[b.state] ?? 3));
    byID("demo-list").replaceChildren(...rest.map((entry) => card(entry, false)));
    const gallery = byID("gallery");
    gallery.hidden = !rest.length;
    gallery.querySelector("summary").textContent = first ? "Browse more demos" : "All demos";
    if (!first) gallery.open = true;
  } catch (error) {
    state.hidden = false;
    byID("gallery-empty").hidden = true;
    // The launcher's messages are Go errors: a sentence once capitalized.
    message.textContent = error.message.charAt(0).toUpperCase() + error.message.slice(1) +
      (/[.!?]$/.test(error.message) ? "" : ".");
  }
}
projectChoice.addEventListener("change", () => refreshGallery(projectChoice.value));
refreshGallery();
