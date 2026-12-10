// The applications of the open setup file, drawn where they are configured: a
// project's Configuration tab, and Installation for a setup file no project
// owns. The form of each
// is built from its chart's own description (stack.yaml): the needs it
// declares, the questions it asks, the Secret keys it leaves to the person
// installing, its profiles and parts. Each need shows what the planner of
// `differently diff` answers for it. Every choice is one key written to the
// setup file by the console, so the file stays the only source. Review shows
// what `differently diff` prints for the stack; Apply runs that plan. No value of a secret is ever sent to
// this page, and none is typed into it: only where a value is.
//
// Each stack opens on how it runs, chosen for the person with one reason
// each (console_stack_setup.go), and on what only they can answer. Every
// other setting of the entry is behind one Customize click.
//
// With hooks.live, as on Installation, each stack also says what runs of it
// now, read without changing anything (console_setup_files.go) and read
// again while the page is open.
import { changing } from "./project-activity.js";

const esc =(v) => String(v ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);

// hooks, all optional: written() after a setting is written, applying() once
// an apply has started, fixedWhere: words that replace the target's menu
// where a project's environment says where it runs, live: show what runs of
// each stack.
export function stacksEditor(box, hooks = {}) {
  let state = null;
  // What runs of each stack, by name, as last read; null until read.
  let live = null;
  let liveTimer = 0;
  const opened = new Date();
  // What is open on the page, per stack: an editor, a review, a message.
  const ui = new Map();
  const timers = new Map();
  let addStatus = "";
  const of = (name) => { if (!ui.has(name)) ui.set(name, {}); return ui.get(name); };

  async function call(path, body) {
    const res = await fetch(path, body === undefined ? {} : { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
    const out = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(out.problem || res.statusText);
    return out;
  }

  const NEED_NAMES = { mysql: "MySQL", redis: "Redis", postgres: "PostgreSQL", objectStorage: "Object storage", sandboxes: "Sandboxes" };
  const PROVIDERS = { managed: "The cloud's own service, created for this stack", container: "A container Differently runs in the cluster, for trying the application out" };
  const providerWords = (s, p) => p === "container" && s.setup && !s.setup.cluster ? "A container Differently runs beside the application, for trying it out" : PROVIDERS[p] || p;
  const STATES = { provided: "provided", unused: "not used", blocked: "blocked", missing: "missing" };
  const LATER = { online: "Can be changed later without a restart.", restart: "Changing it later restarts the server once.", replace: "Changing it later replaces the server." };
  const reference = `<code>env:NAME</code> or <code>file:/path</code>`;

  function field(o) {
    const id = `ov-${esc(o.name)}`;
    let input;
    if (o.type === "enum") {
      input = `<select id="${id}" data-override="${esc(o.name)}">${o.values.map((v) => `<option value="${esc(v.value)}" ${v.value === o.value ? "selected" : ""}>${esc(v.value)}${v.label ? ` (${esc(v.label)})` : ""}</option>`).join("")}</select>`;
    } else if (o.type === "integer") {
      input = `<input id="${id}" data-override="${esc(o.name)}" type="number" step="1" min="${esc(o.min)}" ${o.max ? `max="${esc(o.max)}"` : ""} value="${esc(o.value)}">`;
    } else if (o.type === "boolean") {
      input = `<input id="${id}" data-override="${esc(o.name)}" type="checkbox" ${o.value ? "checked" : ""}>`;
    } else if (o.type === "window") {
      input = `<input id="${id}" data-override="${esc(o.name)}" value="${esc(o.value)}" spellcheck="false">`;
    } else {
      return `<div class="stack-field"><span>${esc(o.name)}</span><code>${esc(o.value)}</code><small>Written in the setup file. Edit it there.</small></div>`;
    }
    const notes = [o.help, o.costs ? `Costs ${o.costs}.` : "", LATER[o.change] || "",
      o.set ? `The profile has ${o.default}.` : "The profile's value."].filter(Boolean).join(" ");
    return `<div class="stack-field"><label for="${id}">${esc(o.name)}</label>${input}<small>${esc(notes)}</small></div>`;
  }

  // needEditor offers the ways a need can be met: the cloud's own service,
  // a container Differently runs, or one the person already runs.
  function needEditor(s, n) {
    if (n.sandbox) {
      const fields = [["url", "Differently API URL", "https://sandboxes.example.com"], ["organization", "Differently organization", "applications"], ["project", "Differently project", s.name], ["template", "Computer template", "workbot-computer"]];
      return `<form class="stack-editor" data-form="sandbox" data-need="${esc(n.role)}">
        ${fields.map(([key,label,hint]) => `<label class="stack-field">${esc(label)}<input data-sandbox="${key}" value="${esc(n.sandbox[key] || "")}" placeholder="${esc(hint)}" spellcheck="false"></label>`).join("")}
        <p class="tag">Use the address the application can reach. Workbot requires HTTPS. Apply supplies a project-scoped key through the chart's Secret.</p>
        <div class="cloud-actions"><button type="submit" class="primary">Save connection</button><button type="button" data-act="cancel">Cancel</button></div></form>`;
    }
    const settable = (n.overrides || []).filter((o) => o.type !== "written");
    const fixed = (n.fixed || []).length
      ? `<details class="stack-more"><summary>Everything else (${n.fixed.length}), fixed by the recipe</summary><dl class="facts">${n.fixed.map((x) => `<dt>${esc(x.setting)}</dt><dd>${esc(x.value)}<div class="tag">${esc(x.why)}</div></dd>`).join("")}</dl></details>` : "";
    const providers = n.providers || [];
    const now = n.existing || (n.how === "existing") ? "existing" : providers.includes(n.how) ? n.how : providers.includes(n.providerDefault) ? n.providerDefault : "existing";
    const body = {
      managed: (now === "managed" ? settable.map(field).join("") + fixed : "") || `<p class="tag">Its size, storage and backups can be adjusted once this is saved.</p>`,
      container: `<p class="tag">One pod and no backups, in the stack's namespace. A database in a container is for the evaluation profile only. The chart's own bundled copy stays switched off. This one is Differently's, so its connection is known and written into the Secret.</p>`,
    };
    const choice = (value, label, inner) => `<label class="check"><input type="radio" name="how" value="${esc(value)}" ${now === value ? "checked" : ""}> ${esc(label)}${value === n.providerDefault ? ` <span class="tag">the profile's choice</span>` : ""}</label>
      <div class="stack-how" data-how="${esc(value)}" ${now === value ? "" : "hidden"}>${inner}</div>`;
    const existing = n.type === "objectStorage"
      ? [["endpoint", "S3 endpoint"], ["bucket", "Bucket name"], ["region", "Region (optional)"],
        ["accessKey", "Access key reference"], ["secretKey", "Secret key reference"]]
        .map(([key, label]) => `<label class="stack-field">${esc(label)}
          <input data-bucket="${key}" value="${esc(n.bucket?.[key] || "")}" ${key.endsWith("Key") ? 'placeholder="env:NAME or file:/path"' : ""} spellcheck="false"></label>`).join("")
        + `<label class="check"><input type="checkbox" data-bucket="pathStyle" ${n.bucket?.pathStyle ? "checked" : ""}> Use path-style addressing</label>`
      : `<div class="stack-field"><label for="need-existing">Where its connection is</label>
          <input id="need-existing" value="${esc(n.existing || "")}" placeholder="env:${esc((s.name + "_" + n.role).toUpperCase().replace(/[^A-Z0-9]/g, "_"))}_URL" spellcheck="false" autocapitalize="off" autocomplete="off">
          <small>Give a credential reference, ${reference}, never the address or the password itself. Differently creates nothing for this need.</small></div>`;
    return `<form class="stack-editor" data-form="need" data-need="${esc(n.role)}">
      ${providers.map((p) => choice(p, providerWords(s, p), body[p] || "")).join("")}
      ${choice("existing", "One I already run", existing)}
      <div class="cloud-actions"><button class="primary" type="submit">Save to the setup file</button>
        <button type="button" data-act="need-defaults" data-need="${esc(n.role)}">${n.optional ? "Do without it" : "Back to the profile's choice"}</button>
        <button type="button" data-act="cancel">Cancel</button></div>
    </form>`;
  }

  function needRow(s, n, u) {
    const kind = [NEED_NAMES[n.type] || n.type, n.version].filter(Boolean).join(" ");
    const editing = u.editing === "need:" + n.role;
    const set = (n.overrides || []).filter((o) => o.set).map((o) => o.name);
    const how = n.existing ? `Read from <code>${esc(n.existing)}</code>` : set.length ? `Adjusted: ${esc(set.join(", "))}` : "";
    const state = n.state ? `<span class="stack-badge ${esc(n.state)}">${esc(STATES[n.state] || n.state)}</span>` : "";
    return `<li class="stack-need"><div class="stack-need-line"><strong>${esc(n.role)}${kind ? `<div class="tag">${esc(kind)}${n.optional ? ", optional" : ""}</div>` : ""}</strong>
        <div><div>${state} ${esc(n.summary)}</div>
          ${n.reason && !n.existing ? `<div class="tag">${esc(n.reason)}</div>` : ""}
          ${how ? `<div class="tag">${how}</div>` : ""}
          ${n.problem ? `<div class="warn">${esc(n.problem)}</div>` : ""}
          ${n.noChoice && !n.problem ? `<div class="tag">${esc(n.noChoice)}</div>` : ""}</div>
        ${editing || n.noChoice ? "" : `<button type="button" data-act="edit" data-what="need:${esc(n.role)}" aria-label="Change ${esc(n.role)}">Change</button>`}</div>
      ${editing ? needEditor(s, n) : ""}</li>`;
  }

  // textRow is one line of the entry with Change beside it.
  function textRow(label, what, value, u, help, placeholder, optional) {
    if (u.editing === what) {
      return `<dt><label for="stack-text">${esc(label)}</label></dt><dd><form class="cloud-actions" data-form="text" data-what="${esc(what)}">
        <input id="stack-text" value="${esc(value)}" placeholder="${esc(placeholder || "")}" spellcheck="false" autocapitalize="off" autocomplete="off">
        <button class="primary" type="submit">Save</button><button type="button" data-act="cancel">Cancel</button></form>
        ${help ? `<div class="tag">${help}</div>` : ""}</dd>`;
    }
    return `<dt>${esc(label)}</dt><dd>${value ? esc(value) : optional ? `<span class="off">not set (optional)</span>` : `<span class="warn">not answered</span>`} <button type="button" class="link" data-act="edit" data-what="${esc(what)}" aria-label="Change ${esc(label)}">Change</button></dd>`;
  }

  function secrets(s, u) {
    if (!s.secrets?.length) return `<p class="tag">The chart reads no Secret keys.</p>`;
    const asked = new Set(todoKeys(s).map((x) => x.key));
    const readBy = s.secrets.some((x) => x.services?.length);
    const rows = s.secrets.map((x) => {
      const what = "secret:" + x.key;
      const can = x.source === "reference" || x.source === "unset";
      let from = x.source === "reference" && x.from ? `<code>${esc(x.from)}</code>`
        : x.source === "unset" ? (x.optional ? `<span class="off">not set (optional)</span>` : `<span class="warn">not given</span>`) : esc(x.from);
      if (x.problem) from += ` <div class="warn">${esc(x.problem)}</div>`;
      if (u.editing === what) {
        from = `<form class="cloud-actions" data-form="text" data-what="${esc(what)}">
          <input id="stack-text" aria-label="Where ${esc(x.key)} is" value="${esc(x.source === "reference" ? x.from : "")}" placeholder="env:${esc(x.key)}" spellcheck="false" autocapitalize="off" autocomplete="off">
          <button class="primary" type="submit">Save</button><button type="button" data-act="cancel">Cancel</button></form>
          <div class="tag">Give a credential reference, ${reference}, never the value.</div>`;
      } else if (asked.has(x.key)) {
        from += ` <span class="tag">asked above</span>`;
      } else if (can) {
        from += ` <button type="button" class="link" data-act="edit" data-what="${esc(what)}" aria-label="Change where ${esc(x.key)} comes from">${x.source === "unset" ? "Give" : "Change"}</button>`;
      }
      return `<tr><td><code>${esc(x.key)}</code>${x.help ? `<div class="tag">${esc(x.help)}</div>` : ""}</td><td>${from}</td>${readBy ? `<td>${x.services?.length ? esc(x.services.join(", ")) : "—"}</td>` : ""}</tr>`;
    }).join("");
    return `<div class="scroll"><table><tr><th>Key</th><th>Comes from</th>${readBy ? "<th>Read by</th>" : ""}</tr>${rows}</table></div>
      <p class="tag">The keys of the one Secret the chart reads, and where each value comes from. A value is never shown here and never written to the setup file. You give the ones only you have as references.</p>`;
  }

  // contract shows the chart and the six items of the chart contract, as
  // differently chart check reports them.
  function contract(s) {
    const c = s.chart;
    if (!c) return "";
    const MARK = { met: "met", "not met": "not met", "not checked": "not checked" };
    const list = (c.items || []).map((it) => `<li class="${esc(it.status.replaceAll(" ", "-"))}"><span class="stack-badge ${it.status === "met" ? "provided" : it.status === "not met" ? "blocked" : "unused"}">${esc(MARK[it.status] || it.status)}</span> ${esc(it.title)}
        ${it.summary ? `<span class="tag">${esc(it.summary)}</span>` : ""}
        ${(it.problems || []).map((x) => `<div class="warn">${esc(x)}</div>`).join("")}
        ${(it.notes || []).map((x) => `<div class="tag">${esc(x)}</div>`).join("")}</li>`).join("");
    const head = c.name ? `<p><code>${esc(c.name)} ${esc(c.version)}</code> ${c.met && (c.items || []).every((it) => it.status === "not checked") ? "was not checked against the chart contract: practice mode renders no chart. A normal run checks it." : c.met ? "meets the chart contract." : `<strong class="warn">does not meet the chart contract</strong>, so it cannot be deployed.`}</p>` : "";
    return `<h3>The chart</h3>${head}
      ${c.problem ? `<div class="notice"><strong>${c.items?.length || c.name ? "Not checked." : "The chart could not be read."}</strong> ${esc(c.problem)}${c.fix ? ` <span class="stack-fix">${String(c.fix).split("\n").map(esc).join("<br>")}</span>` : ""}</div>` : ""}
      ${list ? `<details class="stack-more" ${c.met ? "" : "open"}><summary>The six items of the contract</summary><ol class="stack-contract">${list}</ol>
        ${c.check ? `<p class="tag">The same report from a terminal: <code>${esc(c.check)}</code></p>` : ""}</details>` : ""}`;
  }

  function parts(s) {
    if (!s.parts?.length) return "";
    return `<h3>Optional parts</h3><ul class="stack-parts">${s.parts.map((p) => `<li><label class="check"><input type="checkbox" data-part="${esc(p.name)}" ${p.on ? "checked" : ""} ${p.on && !p.written ? "disabled" : ""}> ${esc(p.name)}</label>
      ${p.description ? `<div class="tag">${esc(p.description)}</div>` : ""}
      ${p.on && !p.written ? `<div class="tag">On because another part needs it.</div>` : p.requires?.length ? `<div class="tag">Turns on ${esc(p.requires.join(", "))} too.</div>` : ""}</li>`).join("")}</ul>`;
  }

  function items(list) {
    return `<ul>${list.map((i) => `<li>${esc(i.what)}${i.billed ? ` <span class="tag">billed while it exists</span>` : ""}${i.detail ? `<div class="tag">${esc(i.detail)}</div>` : ""}</li>`).join("")}</ul>`;
  }

  // Each image the stack runs and the digest diff resolved it to: what is
  // deployed, never the tag alone.
  function images(list) {
    const short = (d) => d ? d.replace(/^sha256:/, "").slice(0, 12) : "";
    return `<ul class="stack-images">${list.map((i) => `<li><code>${esc(i.image)}</code> at <code title="${esc(i.digest)}">${esc(short(i.digest))}</code>${i.pinned ? ` <span class="tag">pinned by the chart</span>` : ""}${i.platform ? ` <span class="tag">${esc(i.platform)}</span>` : ""}${(i.where || []).length ? `<div class="tag">${esc(i.where.join(", "))}</div>` : ""}</li>`).join("")}</ul>`;
  }

  // The review leads with its answer: what it deploys, where it runs, what
  // it creates or changes and whether any of it is risky, and its cost when
  // known. Then Apply. Everything else waits behind details, closed.
  function review(s, u) {
    const p = u.plan;
    if (!p) return "";
    const r = p.review;
    const refused = p.refusals.length > 0;
    const nothing = !refused && p.new.length + p.changes.length + p.restarts.length === 0;
    const part = (title, list, body) => list.length ? `<h4>${esc(title)} (${list.length})</h4>${body}` : "";
    const more = (summary, body) => `<details class="stack-more"><summary>${summary}</summary>${body}</details>`;
    const billed = p.new.filter((i) => i.billed).length;
    const stale = u.planFor !== s.digest;
    const own = p.sample ? "The sample engine's own output" : "What differently diff prints for this stack";
    const answer = r && !refused && !nothing ? answerLines(r) : "";
    // Without a review of its own (the sample engine), the lists are the review.
    const lists = r ? "" : `${part(`What a first install does${billed ? `, ${billed} billed` : ""}`, p.new, items(p.new))}
      ${part("What changes", p.changes, items(p.changes))}
      ${part("What restarts", p.restarts, items(p.restarts))}`;
    const count = (r?.settings || []).reduce((n, g) => n + g.items.length, 0);
    const apply = r ? esc(r.apply) : `Runs exactly what is listed here, in this order: ${esc(p.steps.filter((x) => !x.skip).map((x) => x.title.toLowerCase()).join(", "))}.`;
    return `<section class="stack-review" aria-label="Review of ${esc(s.name)}"><h3>Review</h3>
      ${refused ? `<div class="notice stack-refused"><strong>This cannot be applied yet.</strong><ul>${p.refusals.map((x) => `<li>${esc(x.problem)} <span class="stack-fix">${String(x.fix).split("\n").map(esc).join("<br>")}</span></li>`).join("")}</ul></div>` : ""}
      ${nothing ? `<p>Nothing to do. The stack is already as the setup file says.</p>` : ""}
      ${answer}${lists}
      ${part("What cannot be undone", p.irreversible, `<ul class="stack-forever">${p.irreversible.map((x) => `<li>${esc(x)}</li>`).join("")}</ul>`)}
      ${stale ? `<p class="warn">The setup file changed since this review. Review again.</p>` : ""}
      ${refused || nothing || stale ? "" : `${p.deploys ? `<p class="notice stack-deploys">${esc(p.deploys)}</p>` : ""}
        ${p.irreversible.length ? `<label class="check"><input type="checkbox" data-understood> I have read what cannot be undone.</label>` : ""}
        <p class="cloud-actions"><button type="button" class="primary" data-act="apply" ${p.irreversible.length ? "disabled" : ""}>Apply</button>
        <span class="tag">${apply}</span></p>`}
      <div class="review-more">
        ${count ? more(`${esc(r.settingsTitle)} (${count})`, settingGroups(r.settings)) : ""}
        ${p.images?.length ? more(esc(r?.images || `${p.images.length} images, by digest`), images(p.images)) : ""}
        ${r?.also?.length ? more(`What else it sets up (${r.also.length})`, `<ul class="review-also">${r.also.map((x) => `<li>${esc(x)}</li>`).join("")}</ul>`) : ""}
        ${more(own, `<pre>${esc(p.raw || (nothing ? "It prints nothing for this stack, because there is nothing to change." : "It printed nothing."))}</pre>
          ${p.command ? `<p class="tag">From a terminal, <code>${esc(p.command)}</code> applies the whole file.</p>` : ""}`)}
      </div>
    </section>`;
  }

  // answerLines are the review's answer. A project's page knows the
  // project's estimated cost, which it gives through hooks.cost.
  function answerLines(r) {
    const lines = r.answer.map((l) => ({ ...l }));
    if (hooks.cost) {
      const cost = lines.find((l) => l.id === "cost");
      const line = { id: "cost", title: "What it costs", text: hooks.cost, why: cost ? `${cost.text}. The project's estimate, from its Costs tab.` : "The project's estimate, from its Costs tab." };
      if (cost) Object.assign(cost, line); else lines.push(line);
    }
    return `<dl class="review-answer">${lines.map((l) => `<div class="review-line${l.warn ? " warn" : ""}" data-line="${esc(l.id)}">
      <dt>${esc(l.title)}</dt><dd><strong>${esc(l.text)}</strong>${l.why ? `<small>${esc(l.why)}</small>` : ""}</dd></div>`).join("")}</dl>`;
  }

  // settingGroups are the chart values, by where each comes from, in words
  // first and with the key the chart reads beneath.
  function settingGroups(groups) {
    return groups.map((g) => `<h4>${esc(g.title)}</h4><dl class="review-settings">${g.items.map((x) => `<dt>${esc(x.label)}</dt>
      <dd>${esc(x.value)}<small><code>${esc(x.key)}</code>${x.from ? ` · from ${esc(x.from)}` : ""}</small></dd>`).join("")}</dl>`).join("");
  }

  const STEP = { pending: "not started", running: "running…", done: "done", failed: "failed", skipped: "not needed" };
  function progress(s) {
    const r = s.run;
    if (!r) return "";
    // In a project, an apply that ended before the page opened is told by
    // its Deployments and Activity, not here.
    if (hooks.fixedWhere && r.state !== "running" && new Date(r.finished) < opened) return "";
    const head = r.state === "running" ? "Applying…" : r.state === "done" ? "Applied." : "Stopped.";
    const stop = r.stopped;
    return `<section class="stack-run" aria-label="Apply of ${esc(s.name)}" aria-live="polite"><h3>${head}</h3>
      <ol class="stack-steps">${r.steps.map((x) => `<li class="${esc(x.state)}"><strong>${esc(x.title)}</strong> <span class="stack-state">${esc(STEP[x.state] || x.state)}</span>${x.detail ? `<div class="tag">${esc(x.detail)}</div>` : ""}</li>`).join("")}</ol>
      ${stop ? `<div class="notice stack-refused"><strong>${stop.title ? `Stopped at ${esc(stop.title.toLowerCase())}.` : "It did not start."}</strong> ${esc(stop.problem)} <span class="stack-fix">${esc(stop.fix || "")}</span>
        ${stop.title ? `<div>The steps after it did not start.</div>` : ""}
        ${r.stillRunning?.length ? `<div>Still running: ${esc(r.stillRunning.join("; "))}.</div>` : ""}</div>` : ""}
    </section>`;
  }

  // What only the person can answer, asked on the default path: the chart's
  // version, the profile, the target, unanswered required inputs, Secret
  // keys not given, and a need that cannot be met as written.
  const todoInputs = (s) => (s.inputs || []).filter((i) => i.required && !i.value);
  const todoKeys = (s) => (s.secrets || []).filter((x) => x.source === "unset" && !x.optional);

  function keyRow(x, u) {
    const what = "secret:" + x.key;
    if (u.editing === what) {
      return `<dt><code>${esc(x.key)}</code></dt><dd><form class="cloud-actions" data-form="text" data-what="${esc(what)}">
        <input id="stack-text" aria-label="Where ${esc(x.key)} is" value="" placeholder="env:${esc(x.key)}" spellcheck="false" autocapitalize="off" autocomplete="off">
        <button class="primary" type="submit">Save</button><button type="button" data-act="cancel">Cancel</button></form>
        <div class="tag">Give a credential reference, ${reference}, never the value.</div></dd>`;
    }
    return `<dt><code>${esc(x.key)}</code></dt><dd><span class="warn">not given</span>${x.help ? ` <span class="tag">${esc(x.help)}</span>` : ""}
      <button type="button" class="link" data-act="edit" data-what="${esc(what)}" aria-label="Give where ${esc(x.key)} comes from">Give</button>
      ${x.problem ? `<div class="warn">${esc(x.problem)}</div>` : ""}</dd>`;
  }

  function targetRow(s) {
    const targets = state.targets.some((t) => t.name === s.target) ? state.targets : [{ name: s.target }, ...state.targets];
    if (s.context) return `<dt>Cluster</dt><dd>kubectl context <code>${esc(s.context)}</code> <span class="tag">Differently did not create this cluster. Change it in the setup file.</span></dd>`;
    if (hooks.fixedWhere) return `<dt>Target</dt><dd>${esc(s.targetDetail || s.target)} <span class="tag">${esc(hooks.fixedWhere)}</span></dd>`;
    return `<dt><label for="target-${esc(s.name)}">Target</label></dt><dd><select id="target-${esc(s.name)}" data-choose="target">${targets.map((t) => `<option value="${esc(t.name)}" ${t.name === s.target ? "selected" : ""}>${esc(t.name || "not set")}</option>`).join("")}</select>
      <span class="tag">${s.targetDetail ? esc(s.targetDetail) : `<span class="warn">not one of this setup file's targets</span>`}</span></dd>`;
  }

  function profileRow(s) {
    return `<dt>Profile</dt><dd><span role="radiogroup" aria-label="Profile" class="cloud-actions">${(s.profiles || []).map((p) => `<label class="check"><input type="radio" name="profile-${esc(s.name)}" data-choose="profile" value="${esc(p)}" ${p === s.profile ? "checked" : ""}> ${esc(p)}</label>`).join("")}</span></dd>`;
  }

  function todo(s, u) {
    const rows = [];
    const oci = String(s.release || "").startsWith("oci://");
    if (oci && !s.version) rows.push(textRow("Version", "version", s.version, u, "The chart's version, such as 0.18.46.", "", false));
    if (!s.context && !s.targetDetail && !hooks.fixedWhere) rows.push(targetRow(s));
    if (!s.profile && (s.profiles || []).length > 1) rows.push(profileRow(s));
    for (const i of todoInputs(s)) rows.push(textRow(i.name, "input:" + i.name, i.value, u, esc(i.help || ""), i.example, false));
    for (const x of todoKeys(s)) rows.push(keyRow(x, u));
    const needs = (s.needs || []).filter((n) => n.state === "blocked" || n.state === "missing");
    if (!rows.length && !needs.length) return "";
    return `<section class="stack-todo" aria-label="What ${esc(s.name)} needs from you"><h3>What it needs from you</h3>
      ${rows.length ? `<dl class="facts stack-facts">${rows.join("")}</dl>` : ""}
      ${needs.length ? `<ul class="stack-todo-needs">${needs.map((n) => `<li><strong>${esc(n.role)}</strong> <span class="warn">${esc(n.problem || n.summary)}</span>
        <button type="button" class="link" data-act="customize-need" data-need="${esc(n.role)}">Change how it is met</button></li>`).join("")}</ul>` : ""}
    </section>`;
  }

  // setup is how the stack runs, each choice with its reason in one line.
  // What chose each, in the words of the setup file and of diff, stays
  // under details.
  function setup(s, u) {
    const st = s.setup;
    if (!st) return "";
    // A project's page says where its stack runs under its name, so the
    // card does not say it again there.
    const shown = st.lines.filter((l) => !(hooks.runsOnAbove && l.id === "runs"));
    const lines = shown.map((l) => `<div class="setup-line${l.problem ? " problem" : l.unknown ? " unknown" : ""}" data-line="${esc(l.id)}">
      <dt>${esc(l.title)}</dt><dd><strong>${esc(l.text)}</strong>${l.why ? `<small>${esc(l.why)}</small>` : ""}</dd></div>`).join("");
    const how = shown.filter((l) => l.detail);
    return `<section class="stack-setup" aria-label="How ${esc(s.name)} runs"><dl class="setup-lines">${lines}</dl>
      <div class="setup-actions"><button type="button" data-act="customize" aria-expanded="${u.customize ? "true" : "false"}" aria-controls="customize-${esc(s.name)}">${u.customize ? "Hide the settings" : "Customize"}</button>
        ${how.length ? `<details class="stack-more"><summary>How this was worked out</summary><dl class="facts">${how.map((l) => `<dt>${esc(l.title)}</dt><dd>${esc(l.detail)}</dd>`).join("")}</dl></details>` : ""}</div>
    </section>`;
  }

  // places is runsOn: the rules, a cluster, and the target's container
  // service, offered only once this build can run the stack there.
  function places(s) {
    const st = s.setup;
    if (!st?.places?.length) return "";
    return `<fieldset class="stack-places"><legend>Run it on</legend>
      ${st.places.map((p) => `<label class="stack-place${p.off ? " off" : ""}"><input type="radio" name="runs-${esc(s.name)}" data-runs value="${esc(p.value)}" ${p.value === st.runsOn ? "checked" : ""} ${p.off && p.value !== st.runsOn ? "disabled" : ""}>
        <span><strong>${esc(p.title)}</strong>${p.coming ? ` <span class="stack-badge">coming</span>` : ""}<small>${esc([p.off || p.note, p.change, p.cost].filter(Boolean).join(" "))}</small></span></label>`).join("")}
    </fieldset>`;
  }

  function customize(s, u) {
    const st = s.setup || {};
    const asked = new Set(todoInputs(s).map((i) => i.name));
    const inputs = (s.inputs || []).filter((i) => !asked.has(i.name)).map((i) => textRow(i.name, "input:" + i.name, i.value, u, esc(i.help || ""), i.example, !i.required)).join("");
    const oci = String(s.release || "").startsWith("oci://");
    const net = st.network;
    return `<section class="stack-customize" id="customize-${esc(s.name)}" aria-label="Settings of ${esc(s.name)}">
      <p class="tag">These are the settings of this stack's entry in the setup file. Each change is written there at once, and nothing is deployed until you review and apply it.</p>
      ${places(s)}
      <h3>Application</h3>
      <dl class="facts stack-facts">
        <dt>Chart</dt><dd><code>${esc(s.release || "not set")}</code></dd>
        ${oci && !s.version ? "" : textRow("Version", "version", s.version, u, "The chart's version, such as 0.18.46.", "", !oci)}
        ${!s.context && !s.targetDetail && !hooks.fixedWhere ? "" : targetRow(s)}
        ${!s.profile && (s.profiles || []).length > 1 ? "" : profileRow(s)}
        ${inputs}
      </dl>
      ${parts(s)}
      <h3>Services</h3>
      ${s.needs?.length ? `<ul class="stack-needs">${s.needs.map((n) => needRow(s, n, u)).join("")}</ul>` : `<p class="tag">${s.chart && !s.chart.problem ? "The chart declares none. It needs nothing from outside its own containers." : "Shown once the chart's description can be read."}</p>`}
      <h3>Secret keys</h3>
      ${secrets(s, u)}
      ${net ? `<h3>Network</h3><p>${esc(net.text)}</p><p class="tag">${esc(net.why)}</p>
        ${net.detail ? `<details class="stack-more"><summary>Where it is set</summary><p class="tag">${esc(net.detail)}, before the target's infrastructure is created. It is fixed after that.</p></details>` : ""}` : ""}
      <h3>Scaling</h3>
      ${st.scaling?.length ? `<ul class="stack-scaling">${st.scaling.map((x) => `<li>${esc(x)}</li>`).join("")}</ul><p class="tag">${esc(st.scalingNote)}</p>`
        : `<p class="tag">${s.chart?.items?.length && s.chart.items.every((it) => it.status !== "not checked") ? "The chart sets no number of copies, so one of each service runs." : "Shown once the chart is checked."}</p>`}
      ${st.files ? `<h3>Files</h3>
        <div class="stack-field"><label for="files-days-${esc(s.name)}">Daily backups kept</label><span class="stack-updates-inline"><input id="files-days-${esc(s.name)}" type="number" min="0" max="${st.files.max}" step="1" data-files-days value="${st.files.set ? st.files.days : ""}" placeholder="${st.files.days}"> days</span>
          <small>Of the files the app keeps on disk. 0 keeps none.</small></div>` : ""}
      ${updatesSection(s)}
      ${contract(s)}
      ${st.coming?.length ? `<h3>Coming</h3><p class="tag">Not in this version of Differently yet:</p><ul class="stack-coming">${st.coming.map((x) => `<li>${esc(x)}</li>`).join("")}</ul>` : ""}
    </section>`;
  }

  function stack(s) {
    const u = of(s.name);
    if (s.problem) {
      return `<article class="stack" data-stack="${esc(s.name)}"><h2>${esc(s.name)}</h2><div class="notice"><strong>This entry cannot be used as written.</strong> ${esc(s.problem)}</div></article>`;
    }
    const busy = s.run?.state === "running";
    return `<article class="stack" data-stack="${esc(s.name)}">
      <h2>${esc(s.name)} <span class="tag">${esc(s.status || "")}</span></h2>
      ${hooks.live ? `<p class="stack-live" data-live="${esc(s.name)}">${liveLine(s.name)}</p>` : ""}
      ${s.sample ? `<div class="notice"><strong>Sample data.</strong> The recipes, the review and the apply below are made up to try this page, and nothing is created. Changes are still written to the setup file.</div>` : ""}
      ${s.note ? `<div class="notice">${esc(s.note)}</div>` : ""}
      ${s.update ? `<p class="stack-update"><strong>Update available: ${esc(s.update.version)}.</strong> ${esc(s.update.note || "")}
        <button type="button" data-act="update" data-version="${esc(s.update.version)}" ${busy ? "disabled" : ""}>Set the version and review</button>
        <span class="tag">Nothing is applied until you have reviewed it.</span></p>` : ""}
      ${s.deploys ? `<p class="stack-deploys">${esc(s.deploys)}</p>` : ""}
      ${s.updates && !u.customize ? waitingBlock(s.updates) : ""}
      ${setup(s, u)}
      ${u.customize ? customize(s, u) : ""}
      ${todo(s, u)}
      ${(s.problems || []).length ? `<div class="notice stack-refused"><strong>This stack cannot be deployed as written.</strong><ul>${s.problems.map((x) => `<li>${esc(x)}</li>`).join("")}</ul></div>` : ""}
      <p class="cloud-actions"><button type="button" class="primary" data-act="review" ${busy ? "disabled" : ""}>Review</button>
        <span class="tag" role="status" data-status>${esc(u.status || "")}</span></p>
      ${review(s, u)}${progress(s)}
      <details class="stack-more"><summary>Where these settings are written</summary><p class="tag"><code>${esc(s.file)}:${esc(s.line)}</code>. Commit it to keep these choices.</p></details>
    </article>`;
  }

  // updatesSection is the switch that keeps a stack up to date, and the
  // window updates may start in. It writes the stack's updates block.
  const weekDays = ["mon", "tue", "wed", "thu", "fri", "sat", "sun"];
  const dayNames = { mon: "Mon", tue: "Tue", wed: "Wed", thu: "Thu", fri: "Fri", sat: "Sat", sun: "Sun" };
  // waitingBlock is each newer version the last update or check left for
  // you, from the stack's update record: why, and the steps that move it
  // on, as differently status says them. The setup file's change sits under
  // the step that names it. It is on the stack's card, and in its Updates
  // section once the settings are open.
  function waitingBlock(up) {
    const rows = (up.waiting || []).map((h) => `<li class="stack-waiting-item"><p><strong>${esc(h.why)}</strong></p>
      ${(h.do || []).length ? `<ol class="tag">${h.do.map((d, i) => `<li>${esc(d).replace(/(^|: )(differently .*)$/, "$1<code>$2</code>")}${i === 0 && (h.edit || []).length ? `<pre>${esc(h.edit.join("\n"))}</pre>` : ""}</li>`).join("")}</ol>` : ""}
      ${(h.problems || []).length ? `<ul class="tag">${h.problems.map((p) => `<li>${esc(p)}</li>`).join("")}</ul>` : ""}</li>`).join("");
    return (rows ? `<div class="notice stack-waiting" data-waiting><strong>Waiting for you</strong>${up.checked ? ` <span class="tag">as the last update or check left it, ${esc(up.checked)}</span>` : ""}<ul>${rows}</ul></div>` : "")
      + (up.accepted ? `<p class="tag" data-accepted>${esc(up.accepted)}</p>` : "")
      + (up.last ? `<p class="tag">${esc(up.last)}</p>` : "");
  }

  function updatesSection(s) {
    const up = s.updates;
    if (!up) return "";
    const waiting = waitingBlock(up);
    const signed = up.feed
      ? `Its author publishes a signed update feed${up.pinned ? ", checked against the keys in the setup file" : ""}. Each new version is checked against that signature, and against the chart's sha256, before anything is installed.`
      : "Its chart publishes no signed update feed, so it cannot update without a person. Ask its author for one. Until then, change the version above and review.";
    const exact = String(s.version || "").replace(/^v/, "");
    const upTo = exact.startsWith("0.") ? `${exact.split(".").slice(0, 2).join(".")}.x` : `${exact.split(".")[0]}.x`;
    const off = up.ranged
      ? `The version <code>${esc(s.version)}</code> is a range. A newer version in it waits for you. <code>differently update</code> takes it, through the same review.`
      : exact ? `Turning this on writes the version as <code>^${esc(exact)}</code>, which takes newer ${esc(upTo)} releases and never the next major version.` : "";
    if (!up.auto && up.off) {
      // Its repository deploys it: the loader takes one or the other.
      return `<section class="stack-updates"><h3>Updates</h3>${waiting}
        <label class="check"><input type="checkbox" data-updates="auto" disabled> Keep it up to date</label>
        <p class="tag">Not for this stack. ${esc(up.off)}</p></section>`;
    }
    if (!up.auto) {
      // On a container service nothing runs the updater in a cluster.
      const who = up.service ? `<p class="tag">On ${esc(up.service)} this also writes <code>updates.runner: external</code>: a person, or a schedule of yours, runs <code>differently update --due</code>.</p>` : "";
      return `<section class="stack-updates"><h3>Updates</h3>${waiting}
        <label class="check"><input type="checkbox" data-updates="auto" ${up.feed ? "" : "disabled"}> Keep it up to date</label>
        <p class="tag">${esc(signed)}</p><p class="tag">${off}</p>${up.feed ? who : ""}</section>`;
    }
    const hours = [1, 2, 3, 4, 6, 8, 12, 24];
    const channels = ["stable", "beta"].includes(up.channel) ? ["stable", "beta"] : ["stable", "beta", up.channel];
    return `<section class="stack-updates"><h3>Updates</h3>${waiting}
      <label class="check"><input type="checkbox" data-updates="auto" checked> Keep it up to date</label>
      <p>New versions in <code>${esc(s.version)}</code> are installed in this window: <strong>${esc(up.window)}</strong>.${up.openUntil ? ` It is open now, until ${esc(up.openUntil)}.` : up.next ? ` It next opens ${esc(up.next)}.` : ""}</p>
      ${up.breaking ? `<div class="notice">The range <code>${esc(s.version)}</code> also takes <code>${esc(up.breaking)}</code> and later. A <code>^</code> range stops before <code>${esc(up.breaking)}</code> because it may change how the application works; this one installs it without you whenever its chart allows the update.
        ${s.chart?.version ? `<button type="button" data-act="updates-caret" data-version="^${esc(s.chart.version)}">Keep to ^${esc(s.chart.version)}</button>` : ""}</div>` : ""}
      <p class="tag">${esc(signed)}</p>
      <div class="stack-field"><span>Days</span><span class="stack-updates-days">${weekDays.map((d) => `<label class="check"><input type="checkbox" data-updates-day="${d}" ${(up.days || []).includes(d) ? "checked" : ""}> ${dayNames[d]}</label>`).join("")}</span></div>
      <div class="stack-field"><label for="updates-start-${esc(s.name)}">Starts at</label><span class="stack-updates-inline"><input id="updates-start-${esc(s.name)}" type="time" step="900" data-updates="window.start" value="${esc(up.start)}">
        <label for="updates-hours-${esc(s.name)}">for</label><select id="updates-hours-${esc(s.name)}" data-updates="window.hours">${hours.map((h) => `<option value="${h}" ${h === up.hours ? "selected" : ""}>${h} ${h === 1 ? "hour" : "hours"}</option>`).join("")}</select></span></div>
      <div class="stack-field"><label for="updates-zone-${esc(s.name)}">Time zone</label><span class="stack-updates-inline"><input id="updates-zone-${esc(s.name)}" data-updates="window.timeZone" value="${esc(up.timeZone)}" spellcheck="false" autocomplete="off">
        ${localZone() !== up.timeZone ? `<button type="button" data-act="updates-local-zone">Use ${esc(localZone())}</button>` : ""}</span></div>
      <div class="stack-field"><label for="updates-channel-${esc(s.name)}">Channel</label><select id="updates-channel-${esc(s.name)}" data-updates="channel">${channels.map((c) => `<option value="${esc(c)}" ${c === up.channel ? "selected" : ""}>${esc(c)}</option>`).join("")}</select>
        <small>Beta also takes stable releases.</small></div>
      <div class="stack-field"><span>Runs</span><span role="radiogroup" aria-label="Who runs updates" class="cloud-actions">
        <label class="check"><input type="radio" name="updates-runner-${esc(s.name)}" data-updates="runner" value="cluster" ${up.runner === "cluster" ? "checked" : ""} ${up.service && up.runner !== "cluster" ? "disabled" : ""}> In the cluster</label>
        <label class="check"><input type="radio" name="updates-runner-${esc(s.name)}" data-updates="runner" value="external" ${up.runner === "external" ? "checked" : ""}> On a machine of yours</label></span>
        <small>${up.service
          ? `${up.runner === "external" ? `Run <code>differently update --due</code> on a schedule of yours (cron or CI) where this setup file is and a sign-in can deploy to ${esc(up.service)}. It acts only inside the window. In the cluster is not offered: ` : ""}${esc(up.clusterOff || "")}`
          : up.runner === "external"
            ? "Run <code>differently update --due</code> on a schedule (cron or CI) where this setup file and the cluster are reachable. It acts only inside the window."
            : "Applying installs a small CronJob beside the application, limited to its namespace, that checks the feed when the window opens."}</small></div>
      <details class="stack-more"><summary>What an update does</summary><ol class="tag">
        <li>Reads the feed and checks its signature, that it is current, and that it is for this chart.</li>
        <li>Takes the newest version in the range and the channel, and checks the chart's sha256.</li>
        <li>Waits for you if the new version asks for something new: a need, a Secret key, an input.</li>
        <li>Runs the same steps as Apply: the database snapshot, the migration, the rolling restart.</li>
        <li>Watches the services, and rolls back if they do not stay ready and the migration can be undone. Otherwise it stops there and waits for you.</li>
      </ol></details>
      <p class="tag">Changes here are written to the setup file. Review and Apply install or change the updater.</p></section>`;
  }

  function localZone() {
    try { return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC"; } catch { return "UTC"; }
  }

  // addForm adds an application by its chart's address. Everything else is
  // asked once the chart's description has been read.
  function addForm() {
    const targets = state.targets || [];
    return `<details class="stack stack-add" ${state.stacks.length || !targets.length ? "" : "open"}><summary>Add an application</summary>
      ${targets.length ? "" : `<div class="notice">The setup file has no <code>targets</code> yet, and a stack runs on one. Add a cloud target to <code>differently.yaml</code> and reopen Applications, or open a setup file that already names a target.</div>`}
      <form class="stack-editor" data-form="add">
        <div class="stack-field"><label for="add-name">Name</label><input id="add-name" name="name" required placeholder="openwork" spellcheck="false" autocapitalize="off" autocomplete="off">
          <small>What it creates is named for it. Use lower-case letters, digits and hyphens, at most 40 characters.</small></div>
        <div class="stack-field"><label for="add-release">Chart</label><input id="add-release" name="release" required placeholder="oci://ghcr.io/acme/charts/notes" spellcheck="false" autocapitalize="off" autocomplete="off">
          <small>The chart's <code>oci://</code> address, or a chart's folder beside the setup file.</small></div>
        <div class="stack-field"><label for="add-version">Version</label><input id="add-version" name="version" placeholder="1.4.2" spellcheck="false" autocomplete="off">
          <small>The chart version. An <code>oci://</code> chart needs one.</small></div>
        <div class="stack-field"><label for="add-target">Target</label><select id="add-target" name="target">${targets.map((t) => `<option value="${esc(t.name)}">${esc(t.name)}</option>`).join("")}</select>
          <small>Which of the setup file's targets runs it.</small></div>
        <details class="stack-more"><summary>The chart is in a private registry</summary>
          <div class="stack-field"><label for="add-user">Username</label><input id="add-user" name="username" placeholder="env:REGISTRY_USERNAME" spellcheck="false" autocapitalize="off" autocomplete="off"><small>A credential reference: ${reference}.</small></div>
          <div class="stack-field"><label for="add-pass">Password</label><input id="add-pass" name="password" placeholder="env:REGISTRY_TOKEN" spellcheck="false" autocapitalize="off" autocomplete="off"><small>A credential reference, never the password itself. It pulls the chart and lets the cluster pull the images.</small></div>
        </details>
        <details class="stack-more"><summary>The chart carries no stack.yaml yet</summary>
          <div class="stack-field"><label for="add-description">Description</label><input id="add-description" name="description" placeholder="./stack.yaml" spellcheck="false" autocomplete="off"><small>A description file beside the setup file that stands in for the chart's own.</small></div>
        </details>
        <div class="cloud-actions"><button class="primary" type="submit" ${targets.length ? "" : "disabled"}>Add to the setup file</button>
          <span class="tag" role="status" data-add-status>${esc(addStatus)}</span></div>
      </form></details>`;
  }

  function show() {
    if (!state.file) {
      box.innerHTML = `<div class="notice"><strong>Start with a setup file.</strong> <a href="/settings/installation">Create or open an installation</a>, then return to Applications to add your chart and choose its target. For OpenWork, <a href="/plans">plan the environment here</a>. To see a complete example first, <a href="https://different-ai.github.io/differently/docs/guides/openwork/#deploy-den-with-the-product-cli" target="_blank" rel="noreferrer">follow OpenWork Den from chart to first sign-in</a>.</div>`;
      return;
    }
    if (state.problem) {
      box.innerHTML = `<div class="notice"><strong>The setup file could not be read.</strong> ${esc(state.problem)}</div>`;
      return;
    }
    const none = state.stacks.length ? "" : `<p><code>${esc(state.file)}</code> has no <code>stacks</code> yet.</p>
        <p class="tag">A stack is an application deployed from its Helm chart, such as OpenWork. Add one by its chart's address. The page then reads the chart's description and asks what it needs.</p>`;
    box.innerHTML = none + state.stacks.map(stack).join("") + addForm();
    for (const s of state.stacks) if (s.run?.state === "running") watch(s.name);
  }

  const find = (name) => state.stacks.find((s) => s.name === name);

  // liveLine is what runs of a stack now: the dot and the words a project's
  // status uses, and the version that runs when it was read.
  const clock = (at) => new Date(at).toLocaleTimeString([], { hour: "numeric", minute: "2-digit", second: "2-digit" });
  function liveLine(name) {
    const dot = (tone, text) => `<span class="status" data-tone="${esc(tone)}">${esc(text)}</span>`;
    if (!live) return dot("wait", "Checking what runs…");
    if (live.failed) return dot("warn", "Couldn't check what runs just now");
    const s = live.stacks.get(name);
    if (!s) return dot("wait", "Checking what runs…");
    return dot(s.state.tone, s.state.text) + (s.version ? ` <small class="tag">Version ${esc(s.version)}</small>` : "") +
      ` <small class="tag">Checked ${esc(clock(live.at))}</small>`;
  }

  // readLive reads what runs of each stack of the open file, draws it in
  // place so an open editor is left alone, and reads again in ten seconds,
  // or two while one is changing.
  async function readLive() {
    clearTimeout(liveTimer);
    const file = state?.file;
    if (!file || state.problem) return;
    let read = null;
    try { read = await call("/local/projects/setup-file-status?" + new URLSearchParams({ file })); } catch { /* Said in each line. */ }
    if (!box.isConnected || state?.file !== file) return;
    live = read ? { at: read.at, stacks: new Map((read.stacks || []).map((s) => [s.stack, s])) } : { failed: true };
    for (const line of box.querySelectorAll("[data-live]")) line.innerHTML = liveLine(line.dataset.live);
    const soon = read?.stacks?.some(changing) || state.stacks.some((s) => s.run?.state === "running");
    liveTimer = setTimeout(readLive, soon ? 2000 : 10000);
  }

  // write sends one or more keys of a stack's entry to the setup file. A
  // choice that is refused is drawn again as the file has it when redraw
  // is set: a radio button must not show a place that was not written.
  async function write(name, changes, done, redraw) {
    const s = find(name), u = of(name);
    try {
      const out = await call("/local/stacks/set", { stack: name, digest: s.digest, changes });
      state = out.state;
      u.editing = null;
      u.status = `Wrote ${out.written}.`;
      show();
      hooks.written?.();
      if (done) await done();
    } catch (e) {
      u.status = e.message;
      if (redraw) show();
      const status = box.querySelector(`[data-stack="${CSS.escape(name)}"] [data-status]`);
      if (status) { status.textContent = e.message; status.classList.add("warn"); }
    }
  }

  async function doReview(name) {
    const u = of(name);
    u.status = "Reviewing…";
    show();
    try {
      u.plan = await call("/local/stacks/plan", { stack: name });
      u.planFor = find(name).digest;
      u.status = "";
    } catch (e) { u.plan = null; u.status = e.message; }
    show();
    box.querySelector(`[data-stack="${CSS.escape(name)}"] .stack-review`)?.scrollIntoView({ block: "nearest" });
  }

  function watch(name) {
    if (timers.has(name)) return;
    timers.set(name, setInterval(async () => {
      // A page that moved on stops following.
      if (!box.isConnected) { clearInterval(timers.get(name)); timers.delete(name); return; }
      let run;
      try { run = (await call("/local/stacks/run?stack=" + encodeURIComponent(name))).run; } catch { return; }
      const s = find(name);
      if (!s || !run) return;
      s.run = run;
      if (run.state !== "running") {
        clearInterval(timers.get(name));
        timers.delete(name);
        try { state = await call("/local/stacks"); } catch { /* keep what is shown */ }
        of(name).plan = null;
      }
      // An open editor is left alone while the steps tick.
      if (!of(name).editing) show();
    }, 1000));
  }

  box.addEventListener("click", async (e) => {
    const b = e.target.closest("[data-act]");
    if (!b || !b.closest("[data-stack]")) return;
    const name = b.closest("[data-stack]").dataset.stack;
    const u = of(name);
    const act = b.dataset.act;
    if (act === "edit") { u.editing = b.dataset.what; u.status = ""; show(); box.querySelector("#stack-text, .stack-editor input")?.focus(); }
    if (act === "cancel") { u.editing = null; show(); }
    if (act === "customize") {
      u.customize = !u.customize;
      show();
      if (u.customize) box.querySelector(`#customize-${CSS.escape(name)}`)?.scrollIntoView({ block: "nearest" });
    }
    if (act === "customize-need") {
      u.customize = true; u.editing = "need:" + b.dataset.need; u.status = "";
      show();
      box.querySelector(`#customize-${CSS.escape(name)} .stack-editor`)?.scrollIntoView({ block: "center" });
    }
    if (act === "review") doReview(name);
    if (act === "update") write(name, [{ path: ["version"], value: b.dataset.version }], () => doReview(name));
    if (act === "updates-local-zone") write(name, [{ path: ["updates", "window", "timeZone"], value: localZone() }]);
    if (act === "updates-caret") write(name, [{ path: ["version"], value: b.dataset.version }]);
    if (act === "need-defaults") {
      const role = b.dataset.need;
      const n = find(name).needs.find((x) => x.role === role);
      const changes = [{ path: ["needs", role, "existing"], value: null }, { path: ["needs", role, "provider"], value: null }]
        .concat((n.overrides || []).filter((o) => o.set && o.type !== "written").map((o) => ({ path: ["needs", role, o.name], value: null })));
      write(name, n.type ? changes : changes.slice(0, 2));
    }
    if (act === "apply") {
      b.disabled = true;
      try {
        const understood = Boolean(b.closest(".stack-review").querySelector("[data-understood]")?.checked);
        find(name).run = await call("/local/stacks/apply", { stack: name, plan: u.plan.id, understood });
        u.plan = null; u.status = "";
        show();
        hooks.applying?.();
      } catch (err) { u.status = err.message; u.plan = null; show(); }
    }
  });

  box.addEventListener("change", (e) => {
    const t = e.target;
    const article = t.closest("[data-stack]");
    if (!article) return;
    const name = article.dataset.stack;
    if (t.dataset.choose) write(name, [{ path: [t.dataset.choose], value: t.value }]);
    if ("runs" in t.dataset) write(name, [{ path: ["runsOn"], value: t.value || null }], null, true);
    if ("filesDays" in t.dataset) write(name, [{ path: ["storage", "backupDays"], value: t.value === "" ? null : Number(t.value) }]);
    if (t.dataset.updates === "auto") {
      const s = find(name);
      const changes = [{ path: ["updates", "auto"], value: t.checked ? true : null }];
      // Updates move within a range: an exact version becomes ^ of itself.
      if (t.checked && !s.updates.ranged && s.version) changes.unshift({ path: ["version"], value: "^" + String(s.version).replace(/^v/, "") });
      write(name, changes);
    } else if (t.dataset.updates) {
      const value = t.dataset.updates === "window.hours" ? Number(t.value) : t.value.trim();
      write(name, [{ path: ["updates", ...t.dataset.updates.split(".")], value }]);
    }
    if (t.dataset.updatesDay) {
      const days = [...article.querySelectorAll("[data-updates-day]")].filter((x) => x.checked).map((x) => x.dataset.updatesDay);
      if (!days.length) { t.checked = true; return; }
      write(name, [{ path: ["updates", "window", "days"], value: days }]);
    }
    if (t.dataset.part) {
      const written = find(name).parts.filter((p) => p.written).map((p) => p.name).filter((p) => p !== t.dataset.part);
      if (t.checked) written.push(t.dataset.part);
      // A refused part comes back unticked, with the reason in the status.
      write(name, [{ path: ["parts"], value: written.length ? written : null }], null, true);
    }
    if (t.name === "how") for (const d of t.form.querySelectorAll("[data-how]")) d.hidden = d.dataset.how !== t.value;
    if ("understood" in t.dataset) article.querySelector("[data-act=apply]").disabled = !t.checked;
  });

  box.addEventListener("submit", (e) => {
    e.preventDefault();
    const form = e.target;
    if (form.dataset.form === "add") {
      const v = (n) => form.elements[n].value.trim();
      const body = { name: v("name"), digest: state.digest, release: v("release"), version: v("version"), target: v("target"), description: v("description"), registry: { username: v("username"), password: v("password") } };
      call("/local/stacks/add", body).then((out) => { state = out.state; addStatus = `Wrote ${out.written}.`; show(); box.querySelector(`[data-stack="${CSS.escape(body.name)}"]`)?.scrollIntoView({ block: "start" }); })
        .catch((err) => { const st = form.querySelector("[data-add-status]"); st.textContent = err.message; st.classList.add("warn"); });
      return;
    }
    const name = form.closest("[data-stack]").dataset.stack;
    const s = find(name);
    if (form.dataset.form === "text") {
      const what = form.dataset.what, value = form.querySelector("input").value.trim();
      const path = what === "version" ? ["version"] : what.startsWith("input:") ? ["inputs", what.slice(6)] : ["secrets", what.slice(7)];
      write(name, [{ path, value: value === "" && what !== "version" ? null : value }]);
      return;
    }
    const role = form.dataset.need;
    const n = s.needs.find((x) => x.role === role);
    if (form.dataset.form === "sandbox") {
      const changes = [...form.querySelectorAll("[data-sandbox]")].filter(input => input.value.trim() !== (n.sandbox[input.dataset.sandbox] || ""))
        .map(input => ({path:["needs", role, input.dataset.sandbox], value:input.value.trim() || null}));
      if (changes.length) write(name, changes);
      else { of(name).editing = null; show(); }
      return;
    }
    const how = form.querySelector("input[name=how]:checked").value;
    if (how === "existing") {
      const value = n.type === "objectStorage"
        ? Object.fromEntries([...form.querySelectorAll("[data-bucket]")].map((input) =>
          [input.dataset.bucket, input.type === "checkbox" ? input.checked : input.value.trim()]))
        : form.querySelector("#need-existing").value.trim();
      write(name, [{ path: ["needs", role, "existing"], value }]);
      return;
    }
    // Another way of meeting the need is saved by itself: the settings
    // belong to the one chosen now.
    if (how !== n.how || n.existing) {
      write(name, [{ path: ["needs", role, "provider"], value: how }]);
      return;
    }
    const changes = [];
    for (const input of form.querySelectorAll("[data-override]")) {
      const o = n.overrides.find((x) => x.name === input.dataset.override);
      const value = o.type === "boolean" ? input.checked : o.type === "integer" ? Number(input.value) : input.value;
      if (value !== o.value) changes.push({ path: ["needs", role, o.name], value });
    }
    if (changes.length) write(name, changes); else { of(name).editing = null; show(); }
  });

  return {
    async open() {
      try { state = await call("/local/stacks"); show(); } catch (e) { box.innerHTML = `<p class="error">${esc(e.message)}</p>`; return; }
      if (hooks.live) readLive();
    },
    // review asks for the review of the file's first stack, as Review does.
    review() {
      const s = state?.stacks?.find((x) => !x.problem);
      if (s) doReview(s.name);
    },
  };
}
