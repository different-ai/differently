"use strict";

const byID = (id) => document.getElementById(id);
const state = byID("gallery-state");
const result = byID("demo-result");
const progress = byID("demo-progress");
const actions = byID("demo-actions");
const projectChoice = byID("demo-project");
let project = "";
let currentID = "";
let poll;

function element(tag, text) {
  const node = document.createElement(tag);
  if (text) node.textContent = text;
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

function render(data) {
  const sandbox = data.sandbox;
  const action = data.action;
  result.hidden = false;
  byID("demo-title").textContent = data.title || "Demo";
  const facts = byID("observed");
  facts.replaceChildren();
  actions.replaceChildren();
  if (!sandbox) {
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
  progress.textContent = (status[sandbox.status] || sandbox.status) +
    (sandbox.statusReason ? ". " + sandbox.statusReason : ".");
  if (sandbox.status === "running" && data.phase !== "ready") {
    progress.textContent = "Preparing the workload…";
  }
  for (const [label, value] of [
    ["Sandbox ID", sandbox.id],
    ["Pool", sandbox.pool],
    ["Region", sandbox.region],
    ["Runtime", data.runtimeClass],
    ["Isolation", data.isolation],
    ["Expires", sandbox.expiresAt && new Date(sandbox.expiresAt).toLocaleString()],
  ]) {
    if (value) facts.append(element("dt", label), element("dd", value));
  }
  if (["terminated", "failed", "expired"].includes(sandbox.status)) {
    currentID = "";
    enableLaunch(true);
    return;
  }
  if (data.phase === "ready" && action.kind === "browser") {
    renderBrowserAccess(data);
  }
  if (data.phase === "ready" && action.kind === "artifact") {
    const download = element("button", action.label || "Download artifact");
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
      render({ ...data, link: null, sandbox: { ...sandbox, status: "terminated", statusReason: "" } });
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


async function follow(id) {
  try {
    const data = await (await call("/" + encodeURIComponent(id) + "/result", {})).json();
    if (currentID !== id) return;
    render(data);
    if (currentID && (data.sandbox.status !== "running" || data.phase !== "ready")) {
      poll = setTimeout(() => follow(id), 800);
    }
  } catch (error) {
    progress.textContent = error.message;
  }
}

async function launch(entry, pool, key) {
  enableLaunch(false);
  result.hidden = false;
  byID("demo-title").textContent = entry.demo.title;
  byID("demo-title").focus();
  byID("observed").replaceChildren();
  actions.replaceChildren();
  progress.textContent = "Reviewing placement…";
  try {
    const data = await (await call("/start", { id: entry.demo.id, pool, key, project })).json();
    render(data);
    if (data.sandbox) {
      currentID = data.sandbox.id;
      follow(currentID);
    } else {
      enableLaunch(true);
    }
  } catch (error) {
    progress.textContent = error.message;
    enableLaunch(true);
  }
}

function card(entry, recommended) {
  const demo = entry.demo;
  const article = element("article");
  article.className = "demo-card";
  article.append(element(recommended ? "h2" : "h3", demo.title));
  if (demo.description) article.append(element("p", demo.description));
  if (entry.state !== "ready") {
    article.append(element("p", entry.state === "coming-soon" ? "Coming soon" : "Unavailable. " + entry.reason));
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
  button.className = recommended ? "primary" : "";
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
    byID("recommended").replaceChildren();
    byID("recommended").hidden = !first;
    state.hidden = !!first;
    if (first) {
      byID("recommended").append(card(first, true));
    } else {
      state.textContent = "No demo is ready. Open the gallery for availability.";
    }
    byID("demo-list").replaceChildren(...entries.filter((entry) => entry !== first).map((entry) => card(entry, false)));
    byID("gallery").hidden = !byID("demo-list").childElementCount;
  } catch (error) {
    state.hidden = false;
    state.textContent = error.message;
  }
}
projectChoice.addEventListener("change", () => refreshGallery(projectChoice.value));
refreshGallery();
