// Only these product labels and explicitly selected readings enter the external draft.
const questions = {
  "Start here": "How do I choose a pool and run my first sandbox?",
  Summary: "What am I connected to, which projects do I have, and how do I get something running?",
  "Project setup": "How do I choose between running sandboxes, the OpenWork preset and my own services, and what will the plan create?",
  "Set up providers": "How do I choose a provider and configure it for this installation?",
  "Review installation": "What should I check in the deployment plan before I apply it?",
  "Deployment ready": "How can I connect a client and verify that the deployment is working?",
  "Try a sandbox": "How do I choose an eligible demo and follow its launch progress?",
  "Create sandbox": "What do I need to choose at this step to launch a sandbox?",
  Projects: "How do I read a project’s saved plans, and what is the difference between saved, deployed and running?",
  Sandboxes: "How do I interpret sandbox states and decide what to check next?",
  Workspaces: "How can I tell which workspace my sandbox can use?",
  Storage: "How do I check which storage is available to my sandboxes?",
  "Sandbox capacity": "How do I interpret pool health, capacity and placement eligibility?",
  Pools: "How do I interpret pool health, capacity and placement eligibility?",
  "Cloud resources": "How do I compare my configuration with the discovered cloud resources?",
  "This machine": "How do I interpret the tools and prerequisites detected on this machine?",
  "Live activity": "How do I follow current sandbox activity and investigate a change?",
  Usage: "How should I interpret the runtime and cost estimates for this reporting period?",
  "Audit log": "How can I use the audit log to understand a recent action?",
  Installation: "Where can I see how this installation is configured?",
  Applications: "How do I check an application’s configuration and deployment status?",
  Stacks: "How do I check a stack’s configuration and deployment status?",
  "Setup file": "How do I review the proposed changes to my setup file?",
  "Cloud secrets": "How do I configure a cloud credential reference for a provider?",
  "API keys": "How do I choose the right scopes for a new API key?",
  Organizations: "How do organizations, projects and quotas fit together?",
  "Trust report": "What do the reported trust boundaries tell me about sandbox placement?",
  Snapshots: "How can I tell which snapshot can restore a sandbox?",
  Policies: "How do placement policies determine where a sandbox can run?",
  Secrets: "How do I set up a stored credential and reference it from a pool?",
  Settings: "How can I check this console’s connection settings?",
  "Live routing": "How should I read the routing diagram and investigate a placement decision?",
  Providers: "How do I read the pool status and choose a provider for my workload?",
  Connect: "How do I connect this console to my Differently server?",
  "Sign in": "How do I sign in to this console?",
  "Dashboard sign in": "Which API key do I need to sign in to the built-in dashboard?",
};

const tourQuestions = {
  "Your cloud keys never reach us": "What can I generate without a cloud login, and how does Azure authentication work when I deploy?",
  "Choose your cloud": "How do I choose a cluster and switch clouds later?",
  "Inspect the code and the plan": "Where can I inspect the source code and review the generated Terraform or Helm files before deploying?",
  "Deploy when you’re ready": "How do I choose between deploying from my terminal and using GitHub Actions?",
};

export function deploymentCounts(screen, doc) {
  const selector = {Summary:"#summary-body"}[screen];
  if (!selector) return;
  const data = doc.querySelector(selector + " .deployment-overview")?.dataset;
  if (data && /^\d{1,8}$/.test(data.components) && /^\d{1,8}$/.test(data.priced) && Number(data.priced) <= Number(data.components)) {
    return {components:Number(data.components), componentsPriced:Number(data.priced)};
  }
}

function screenFacts(screen, doc) {
  const deployment = deploymentCounts(screen, doc);
  if (deployment) return ["Selected deployment: " + deployment.components + " components, " + deployment.componentsPriced + " with monthly estimates."];
  if (screen === "Summary") {
    const counts = [];
    for (const stat of doc.querySelectorAll("#summary .ds-stats > div")) {
      const label = stat.querySelector("dt")?.textContent;
      const value = stat.querySelector("dd")?.textContent.trim();
      if (["Healthy pools", "Occupied slots", "Running sandboxes"].includes(label) &&
          value && /^[\d.,\s/—]+$/u.test(value) && value.length <= 45) {
        counts.push(label + ": " + (value === "—" ? "unavailable" : value));
      }
    }
    const slots = doc.querySelector("#summary .ds-stats meter")?.getAttribute("aria-valuetext");
    if (/^\d{1,15} of \d{1,15} configured slots occupied$/.test(slots)) {
      counts.push("Pools reporting limits: " + slots);
    }
    return counts.length ? ["Visible to the current key:", ...counts] : [];
  }
  if (screen === "Usage") {
    const filters = doc.querySelector("#usage-report .ds-usage-controls");
    const hours = filters?.querySelector('[name="period"]')?.value;
    const group = filters?.querySelector('[name="group"]')?.value;
    const facts = [];
    if (["24", "168", "720"].includes(hours)) facts.push("Records overlapping the last " + hours + " hours");
    if (["pool", "project", "trust"].includes(group)) facts.push("Grouped by " + group);
    return facts;
  }
  if (screen === "Create sandbox" || screen === "Try a sandbox") {
    const step = doc.querySelector('.launch-steps [aria-current="step"], #demo-steps [aria-current="step"]');
    const phase = step?.textContent.trim();
    return !step?.closest("[hidden]") && ["Environment", "Configuration", "Review", "Connect", "Placing", "Starting", "Preparing", "Ready"].includes(phase)
      ? ["Current step: " + phase] : [];
  }
  // A scoped count can give context without including names, commands or table contents.
  const view = doc.querySelector("#view");
  if (view && view.dataset.askScreen !== screen) return [];
  const table = [...doc.querySelectorAll("main table")].find(el => el.getClientRects().length && !el.closest("details:not([open])"));
  if (!table) return [];
  const rows = [...table.rows].filter(row => row.getClientRects().length && row.querySelector("td:not([colspan])"));
  return rows.length ? ["Rows shown in the first table: " + rows.length] : [];
}

const stepQuestions = {
  Start: "Which way of starting fits what I want to run?",
  "Saved plan": "How do I review this plan and deploy it when I’m ready?",
  Provider: "Which provider fits what I want to run?",
  Configuration: "What does each choice add to the plan, and which choices does my cloud bill for?",
  Connection: "How can I check my CLI sign-in or continue with a plan?",
  Runtime: "Where can I run sandboxes, and which pool should I choose?",
  Services: "Which services does this preset include and what can I change?",
  Review: "What will be created, and which actions only save or export the plan?",
};

export function setupStep(doc) {
  if (doc.querySelector("#saved")?.hidden === false) return "Saved plan";
  const label = doc.querySelector('#install-steps [aria-current="step"], .environment .progress [aria-current="step"]')?.textContent.trim();
  return Object.hasOwn(stepQuestions, label) ? label : undefined;
}

export function askOpenWorkHref(screen, doc) {
  if (doc && screen === "Set up providers") {
    if (doc.querySelector("#connection-ready")?.hidden === false) screen = "Deployment ready";
    else if (doc.querySelector("#review-card")?.hidden === false) screen = "Review installation";
  }
  let prompt = "How do I get started with the Differently console?";
  if (Object.hasOwn(questions, screen)) {
    prompt = `I'm on the ${screen} screen in Differently. ${questions[screen]}`;
    const step = doc && ["Project setup", "Set up providers"].includes(screen) && setupStep(doc);
    if (step) {
      prompt = `I'm on the ${step} step in ${screen} in Differently. ${stepQuestions[step]}`;
    } else if (doc && screen === "Start here") {
      const step = doc.querySelector("#start-tour:not([hidden]) [data-tour-step]:not([hidden]) h1")?.textContent.trim();
      if (Object.hasOwn(tourQuestions, step)) {
        prompt = `I'm on the ${screen} screen in Differently, at the “${step}” step. ${tourQuestions[step]}`;
      }
    } else if (doc) {
      const context = screenFacts(screen, doc);
      if (context.length) prompt += "\n\n" + context.join("\n");
    }
  }
  const link = new URL("openwork://chat");
  link.searchParams.set("prompt", prompt);
  return link.href;
}

// Keep the first click a native app link. The page also offers the exact draft
// for browsers without an OpenWork protocol handler or clipboard permission.
export function bindAskOpenWork(link, screen) {
  const bar = link.closest("[data-ask-bar]");
  let preview;
  function refresh() {
    link.href = askOpenWorkHref(screen(), document);
  }
  for (const event of ["focus", "pointerdown", "contextmenu"]) link.addEventListener(event, refresh);
  link.addEventListener("click", () => {
    refresh();
    preview?.remove();
    preview = document.createElement("details");
    preview.className = "ask-preview";
    const heading = document.createElement("summary");
    heading.textContent = "View or copy the OpenWork question";
    const field = document.createElement("textarea");
    field.readOnly = true;
    field.setAttribute("aria-label", "Question and screen context");
    field.value = new URL(link.href).searchParams.get("prompt");
    field.rows = field.value.split("\n").length + 2;
    const copy = document.createElement("button");
    copy.type = "button";
    copy.textContent = "Copy question";
    copy.addEventListener("click", async () => {
      try {
        await navigator.clipboard.writeText(field.value);
        copy.textContent = "Copied";
      } catch {
        field.focus();
        field.select();
      }
    });
    preview.append(heading, field, copy);
    bar.after(preview);
  });
  refresh();
  return () => { preview?.remove(); refresh(); };
}
