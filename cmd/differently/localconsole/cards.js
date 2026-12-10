// The parts Summary, a project and project setup share: provider marks, a
// status that reads without color, the outline of what a plan includes, and
// the plan card with its three separate facts.
import { el, json } from "./local-dom.js";
import { paths, planPath, projectPath, setupPath } from "./routes.js";

// Practice mode marks every page it serves. Cards and reviews say the word too.
// Read once, in the browser. Tests load this module in Node, which has no page.
export const practice = typeof document !== "undefined" && Boolean(document.querySelector('meta[name="differently-practice"]'));

export const providerNames = {
  gcp: "Google Cloud", azure: "Microsoft Azure", aws: "AWS", context: "Kubernetes", kubernetes: "Kubernetes",
  opensandbox: "OpenSandbox", daytona: "Daytona", freestyle: "Freestyle", devhost: "Local runtime", fake: "simulated capacity",
};
const markFiles = { gcp: "gcp", azure: "azure", aws: "aws", context: "kubernetes", kubernetes: "kubernetes", opensandbox: "opensandbox", daytona: "daytona", freestyle: "freestyle" };

const svgPaths = {
  app: '<rect x="3" y="4" width="18" height="14" rx="3"/><path d="M3 9h18M7 6.5h.1M10 6.5h.1"/>',
  database: '<ellipse cx="12" cy="5.5" rx="7.5" ry="2.8"/><path d="M4.5 5.5v13c0 3.7 15 3.7 15 0v-13M4.5 12c0 3.7 15 3.7 15 0"/>',
  cache: '<path d="M13 2.5 5 13.5h6l-1 8 8-11h-6z"/>',
  compute: '<rect x="3.5" y="4" width="17" height="7" rx="2"/><rect x="3.5" y="13" width="17" height="7" rx="2"/><path d="M7.5 7.5h.1M7.5 16.5h.1"/>',
  sandboxes: '<path d="M12 2.8 3.5 7.4v9.2l8.5 4.6 8.5-4.6V7.4z"/><path d="m3.5 7.4 8.5 4.7 8.5-4.7M12 12.1v9.1"/>',
  devhost: '<rect x="3" y="4.5" width="18" height="12" rx="2"/><path d="M8.5 20h7M12 16.5V20"/>',
  link: '<path d="M10 14a4.5 4.5 0 0 0 6.4 0l3-3a4.5 4.5 0 0 0-6.4-6.4l-1 1"/><path d="M14 10a4.5 4.5 0 0 0-6.4 0l-3 3a4.5 4.5 0 0 0 6.4 6.4l1-1"/>',
  off: '<circle cx="12" cy="12" r="8.5"/><path d="m6 18 12-12"/>',
};
export function icon(name) {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("aria-hidden", "true");
  for (const [key, value] of Object.entries({ fill: "none", stroke: "currentColor", "stroke-width": "1.6", "stroke-linecap": "round", "stroke-linejoin": "round" })) svg.setAttribute(key, value);
  svg.innerHTML = svgPaths[name] || svgPaths.sandboxes;
  return svg;
}

// A provider's mark is decoration beside its name, so it has no text of its own.
export function mark(provider, small) {
  const box = el("span", "", "mark" + (small ? " mark-small" : ""));
  box.setAttribute("aria-hidden", "true");
  if (markFiles[provider]) {
    const img = el("img");
    img.src = "/" + markFiles[provider] + ".png";
    img.alt = "";
    box.append(img);
  } else box.append(icon(provider === "devhost" ? "devhost" : "sandboxes"));
  return box;
}

export function iconMark(name) {
  const box = el("span", "", "mark");
  box.setAttribute("aria-hidden", "true");
  box.append(icon(name));
  return box;
}

export function status(tone, text) {
  const node = el("span", text, "status");
  node.dataset.tone = tone;
  return node;
}

export function link(label, href, cls) {
  const a = el("a", label, cls);
  a.href = href;
  return a;
}

export function button(label, onclick, cls = "btn") {
  const b = el("button", label, cls);
  b.type = "button";
  b.onclick = onclick;
  return b;
}

export const post = (path, body) => json(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });

// The addresses themselves are in routes.js.
export const projectHref = id => projectPath(id);
export const setupHref = (project, extra) => setupPath(project, extra?.start);
export const planHref = planPath;

// What a plan includes, from the outline the server works out of the setup file.
export function outlineView(outline, { connections = true } = {}) {
  const box = el("div", "", "outline");
  const parts = el("ul", "", "outline-parts");
  for (const part of outline.parts) {
    const item = el("li", "", "outline-part" + (part.off ? " is-off" : ""));
    item.dataset.part = part.id;
    const title = el("div", "", "outline-part-title");
    title.append(el("strong", part.title), el("span", part.state));
    if (part.billable) title.append(el("span", "Billable", "tag-billable"));
    item.append(icon(part.id), title, el("p", part.summary));
    for (const text of part.unknown || []) {
      const unknown = el("p", "", "outline-unknown");
      unknown.append(el("strong", "Not known: "), text);
      item.append(unknown);
    }
    parts.append(item);
  }
  box.append(parts);
  if (!connections) return box;
  if (outline.connections.length) {
    const links = el("ul", "", "outline-links");
    links.setAttribute("aria-label", "Service connections");
    for (const c of outline.connections) {
      const item = el("li");
      item.append(el("b", c.from), " to ", el("b", c.to), " · " + c.summary);
      links.append(item);
    }
    box.append(el("h3", "Service connections"), links);
  }
  if (outline.connectionDetails.length) {
    const details = el("details");
    const list = el("ul");
    for (const line of outline.connectionDetails) list.append(el("li", line));
    details.append(el("summary", "Connection details"), list);
    box.append(details);
  }
  return box;
}

// The short list of what a plan includes, for a card.
export function includedChips(outline) {
  const list = el("ul", "", "plan-includes");
  list.setAttribute("aria-label", "Included in this plan");
  for (const part of outline.parts) {
    if (part.id === "sandboxes" && part.off) continue;
    const item = el("li", part.off ? part.title + " off" : part.title + " · " + part.state, part.off ? "is-off" : "");
    list.append(item);
  }
  return list;
}

export const nextLabel = plan => plan.outline?.next === "infrastructure" ? "Review infrastructure" : "Review services";

// Three facts about a plan, each from its own evidence: the file on this
// machine, the Helm release on its cluster, and the replicas that are ready.
export function planFacts(plan, observation) {
  const where = plan.cloud ? providerNames[plan.cloud] : "the cluster";
  const facts = { saved: ["good", "Plan saved locally"], deployed: ["wait", "Checking…"], running: ["wait", "Checking…"] };
  if (!observation) return facts;
  const unknown = {
    "no-tools": "Couldn't check, because kubectl and helm are needed to read the cluster.",
    "no-context": plan.cloud ? "Not deployed. This machine has no connection to the planned cluster yet." : "Couldn't check, because kubectl has no context named " + plan.context + " on this machine.",
    unreachable: observation.signIn ? "Couldn't check. Sign in first." : "Couldn't check, because " + where + " did not answer.",
    platform: "Not read, because it runs on " + observation.platform + ", which this console does not read yet.",
  }[observation.reason];
  if (observation.deployment === "unknown") {
    const none = observation.reason === "no-context" && plan.cloud;
    const quiet = none || observation.reason === "platform";
    facts.deployed = [quiet ? "idle" : "warn", unknown || "Couldn't check the cluster"];
    facts.running = ["idle", none ? "Nothing running from this plan" : "Not checked"];
    return facts;
  }
  facts.deployed = {
    none: ["idle", "Not deployed"], deployed: ["good", "Deployed. Helm reports the release deployed."],
    failed: ["bad", "Deployment failed. Helm reports a failed release."], "in-progress": ["wait", "Deployment in progress"],
  }[observation.deployment];
  if (observation.deployment === "none") facts.running = ["idle", "Nothing running from this plan"];
  else if (!observation.workloads) facts.running = ["warn", "Couldn't read the services' replicas"];
  else if (!observation.desired) facts.running = ["idle", "Scaled to zero"];
  else {
    const all = observation.ready === observation.desired;
    facts.running = [all ? "good" : "warn", `${observation.ready} of ${observation.desired} replicas ready`];
  }
  return facts;
}

// What a provider still needs, as a list that reads without color: a green
// check for a step that is done, a hollow circle for one still to do, and a
// triangle for one that was tried and refused. Each says why in a sentence.
const stepWords = { done: "Done", todo: "To do", failed: "Needs attention" };
const stepShapes = {
  done: '<circle cx="12" cy="12" r="9.5" fill="currentColor" stroke="none"/><path class="step-tick" d="m7.6 12.4 3 3 5.8-6.3"/>',
  todo: '<circle cx="12" cy="12" r="8.6"/>',
  failed: '<path d="M12 3.6 21.6 20H2.4z"/><path d="M12 10v4.6M12 17.4h.01"/>',
};
function stepIcon(state) {
  const svg = icon("");
  svg.setAttribute("class", "step-icon");
  svg.setAttribute("stroke-width", "1.8");
  svg.innerHTML = stepShapes[state] || stepShapes.todo;
  return svg;
}

// again runs the check once more and redraws the list.
export function setupSteps(provider, steps, again) {
  const list = el("ol", "", "steps");
  list.setAttribute("aria-label", providerNames[provider] + " setup steps");
  // The first step that is not done is the one to act on. The ones after it wait.
  const next = steps.find(step => step.state !== "done");
  for (const step of steps) {
    const item = el("li", "", "step");
    item.dataset.state = step.state;
    const copy = el("div", "", "step-copy");
    const title = el("strong");
    title.append(el("span", stepWords[step.state] + ": ", "visually-hidden"), step.title);
    copy.append(title, el("p", step.detail));
    if (step === next) {
      const actions = el("p", "", "step-actions");
      if (step.signIn) actions.append(signIn(provider, again, { cls: "btn btn-small btn-primary" }));
      if (step.link) {
        const guide = link("Open the install guide", step.link, "btn btn-small");
        guide.target = "_blank"; guide.rel = "noreferrer";
        actions.append(guide);
      }
      if (step.command) {
        const command = el("span", step.signIn ? "or run " : "Run ", "step-command");
        command.append(el("code", step.command));
        actions.append(command);
      }
      actions.append(button("Check again", again, "btn btn-small"));
      copy.append(actions);
    }
    item.append(stepIcon(step.state), copy);
    list.append(item);
  }
  return list;
}

// A button that opens a provider's checklist in place, for a page that is not
// Summary. The check runs when it is first opened.
export function setupStepsToggle(provider) {
  const box = el("div", "", "steps-box");
  const panel = el("div");
  panel.hidden = true;
  const toggle = button("View setup steps", async () => {
    if (!panel.hidden) { panel.hidden = true; toggle.setAttribute("aria-expanded", "false"); return; }
    panel.hidden = false;
    toggle.setAttribute("aria-expanded", "true");
    panel.replaceChildren(status("wait", "Checking…"));
    try {
      const { steps } = await post("/local/connections/check", { provider });
      panel.replaceChildren(setupSteps(provider, steps, () => { panel.hidden = true; toggle.click(); }));
    } catch { panel.replaceChildren(status("warn", "Couldn't check this machine. Try again.")); }
  }, "btn btn-small");
  toggle.setAttribute("aria-expanded", "false");
  box.append(toggle, panel);
  return box;
}

// The command that signs each cloud's CLI in again, as diff and status
// name it when a sign-in stops them.
export const signInCommands = { gcp: "gcloud auth login", azure: "az login", aws: "aws sso login" };

// signInCommand is that command, to put beside a Sign in button.
export function signInCommand(cloud) {
  const command = el("span", " or run ", "step-command");
  if (signInCommands[cloud]) command.append(el("code", signInCommands[cloud]));
  else command.replaceChildren();
  return command;
}

export function signInButton(cloud, after) {
  // AWS has no sign-in the console can start: its steps are on Summary.
  if (cloud === "aws" && !practice) return link("View setup steps", paths.summary + "?steps=aws", "btn btn-small");
  return signIn(cloud, after, { again: true });
}

const pause = ms => new Promise(resolve => setTimeout(resolve, ms));

// A sign-in the console starts with the cloud's own CLI, which opens the
// browser. The control follows it: while the CLI waits it says so, with the
// sign-in page's address in case no window opened; when the CLI finishes it
// calls after, which checks again; when it fails it says why. No reload and
// no second click.
export function signIn(cloud, after, { label = "Sign in", cls = "btn btn-small", again = false, alive = () => true } = {}) {
  const box = el("span", "", "sign-in");
  const start = button(label, go, cls);
  box.append(start);
  const live = () => box.isConnected && alive();
  const check = () => button("Check again", after, "btn btn-small");
  function waiting(address) {
    const parts = [status("wait", "Finish signing in in the window that opened.")];
    if (address) {
      const page = link("Open the sign-in page", address, "btn btn-small");
      page.target = "_blank"; page.rel = "noreferrer";
      parts.push(page);
    }
    if (again) parts.push(check());
    box.replaceChildren(...parts);
  }
  async function go() {
    start.disabled = true;
    try { await post("/local/install/login/" + cloud, {}); }
    catch { start.disabled = false; start.textContent = "Retry sign-in"; return; }
    waiting();
    const until = Date.now() + 6.5 * 60_000;
    let shown;
    while (Date.now() < until) {
      await pause(1500);
      if (!live()) return;
      let login;
      try { login = await json("/local/install/login/" + cloud); } catch { continue; }
      if (!live()) return;
      if (login.status === "done") { await after(); return; }
      if (login.status === "failed") {
        const retry = button("Try again", () => { box.replaceChildren(start); go(); }, "btn btn-small");
        box.replaceChildren(status("warn", "The sign-in did not finish"), el("span", login.problem || "", "sign-in-why"), retry, check());
        return;
      }
      if (login.address && login.address !== shown) { shown = login.address; waiting(shown); }
    }
    if (live()) box.replaceChildren(status("warn", "No sign-in yet"), button("Try again", () => { box.replaceChildren(start); go(); }, "btn btn-small"), check());
  }
  return box;
}

// A plan as a project shows it: what it is, what it includes, the three facts
// and one action. The plan's own page passes its actions; a project links to it.
export function planCard(plan, { heading = "h3", action = true, onObserve } = {}) {
  const card = el("article", "", "plan-card");
  card.dataset.plan = plan.name;
  const head = el("div", "", "plan-head");
  const title = el("div");
  const name = el(heading, plan.name);
  if (practice) name.append(el("span", "Practice", "tag-practice"));
  title.append(name, el("p", [plan.outline?.title, plan.outline?.where].filter(Boolean).join(" · ")));
  head.append(mark(plan.cloud || "context"), title);
  card.append(head);
  if (plan.outline) card.append(includedChips(plan.outline));
  const alert = el("div");
  const list = el("dl", "", "plan-facts");
  const rows = {};
  for (const [key, label] of [["saved", "Saved"], ["deployed", "Deployed"], ["running", "Running"]]) {
    rows[key] = el("dd");
    list.append(el("dt", label), rows[key]);
  }
  const actions = el("div", "", "ph-actions");
  const open = link(nextLabel(plan), planHref(plan), "btn-primary");
  if (action) actions.append(open);
  if (practice) card.append(el("p", "In practice mode this plan is a file in the practice folder, and its cloud and its cluster are simulated.", "practice-note"));
  card.append(alert, list, actions);
  card.actions = actions;
  function draw(observation) {
    const facts = planFacts(plan, observation);
    for (const key of Object.keys(rows)) rows[key].replaceChildren(status(...facts[key]));
    alert.replaceChildren();
    if (observation?.signIn) {
      const note = el("div", "", "plan-alert");
      note.setAttribute("role", "status");
      note.append(el("p", `Sign in to ${providerNames[observation.signIn]} to check this cluster.`), signInButton(observation.signIn, observe), signInCommand(observation.signIn));
      alert.append(note);
    }
    if (observation) open.textContent = planStage(plan, observation) === "infrastructure" ? "Review infrastructure" : plan.preset !== "sandboxes" && (observation.deployment === "unknown" || observation.deployment === "none") ? "Review services" : "Open plan";
    card.dataset.deployment = observation?.deployment || "checking";
  }
  // While a deployment is coming up the facts are read again, so the
  // replicas are seen to become ready without a reload.
  let run = 0;
  async function observe(follow = 0) {
    const mine = follow ? run : ++run;
    if (!follow) draw();
    let observation;
    try { observation = await json("/local/projects/plan-status?" + new URLSearchParams({ file: plan.file })); }
    catch { observation = { deployment: "unknown" }; }
    if (!card.isConnected || mine !== run) return observation;
    draw(observation); onObserve?.(observation);
    const coming = observation.deployment === "in-progress" || (observation.deployment === "deployed" && observation.workloads && observation.ready < observation.desired);
    if (coming && follow < 20) setTimeout(() => { if (mine === run) observe(follow + 1); }, 2000);
    return observation;
  }
  draw();
  card.observe = observe;
  return card;
}

// Which review comes next. A planned cloud cluster is reviewed first; once
// this machine has its context, the services are.
export function planStage(plan, observation) {
  if (plan.outline?.next !== "infrastructure") return "services";
  // A stack on a container service is read from its target's state, which
  // does not say whether the target's network exists. This machine having
  // the context of the target's cluster does: the infrastructure apply
  // ends by making it. Without that sign, and until the stack is deployed,
  // the infrastructure review comes first: it says when nothing is left to
  // change, and the page that ran it moves on.
  if (observation?.platform) return observation.connected || ["deployed", "failed", "in-progress"].includes(observation.deployment) ? "services" : "infrastructure";
  const connected = observation && (observation.deployment !== "unknown" || observation.reason === "unreachable");
  return connected ? "services" : "infrastructure";
}

// How a provider's connection reads, from the evidence the console has. A
// selected account or context is a local setting: it is not proof of access.
export function connectionReading(provider, state) {
  const name = providerNames[provider];
  const cli = { gcp: "gcloud", azure: "az", aws: "aws", kubernetes: "kubectl" }[provider];
  switch (state) {
    case "verified": return { tone: "good", text: "Connected" };
    case "selected": return { tone: "idle", text: "Account selected, access not checked", action: "check" };
    case "context": return { tone: "idle", text: "Cluster selected, access not checked", action: "check" };
    case "no-account": return { tone: "warn", text: "Sign-in needed", action: provider === "aws" && !practice ? "steps" : "sign-in" };
    case "no-context": return { tone: "warn", text: "No cluster selected", action: "steps" };
    case "missing": return { tone: "idle", text: `The ${cli} CLI is not installed`, action: "steps" };
    case "checking": return { tone: "wait", text: "Checking…" };
    default: return { tone: "warn", text: "Couldn't verify access", action: provider === "kubernetes" || provider === "aws" ? "check" : "sign-in", name };
  }
}
