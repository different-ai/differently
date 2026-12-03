// The Stacks page: the stacks of the open setup file, filled in before anyone
// touches them. Each need is one line and a reason; Change opens it in place.
// Every choice is one key written to the setup file by the console, so the
// file stays the only source. Review says what applying would do; Apply runs
// the reviewed plan and shows each step. No value of a secret is ever sent to
// this page, and none is typed into it: only where a value is.
export function stacksPage({ esc }) {
  const box = document.querySelector("#stacks-body");
  let state = null;
  // What is open on the page, per stack: an editor, a review, a message.
  const ui = new Map();
  const timers = new Map();
  const of = (name) => { if (!ui.has(name)) ui.set(name, {}); return ui.get(name); };

  async function call(path, body) {
    const res = await fetch(path, body === undefined ? {} : { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
    const out = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(out.problem || res.statusText);
    return out;
  }

  const NEED_NAMES = { mysql: "MySQL", redis: "Redis", postgres: "PostgreSQL" };
  const PROVIDERS = { managed: "The cloud's own service", container: "A container in the cluster" };
  const LATER = { online: "Can be changed later without a restart.", restart: "Changing it later restarts the server once.", replace: "Changing it later replaces the server." };
  const reference = `<code>env:NAME</code>, <code>file:/path</code> or <code>secret:NAME</code>`;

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

  function needEditor(s, n) {
    const settable = (n.overrides || []).filter((o) => o.type !== "written");
    const providers = (n.providers || []).length > 1
      ? `<div class="stack-field"><label for="need-provider">Supplied by</label><select id="need-provider">${n.providers.map((p) => `<option value="${esc(p)}" ${p === (n.provider || n.providerDefault) ? "selected" : ""}>${esc(PROVIDERS[p] || p)}</option>`).join("")}</select>
          <small>Changing this is saved by itself: the settings below belong to the one chosen now.</small></div>` : "";
    const fixed = (n.fixed || []).length
      ? `<details class="stack-more"><summary>Everything else (${n.fixed.length}), fixed by the recipe</summary><dl class="facts">${n.fixed.map((x) => `<dt>${esc(x.setting)}</dt><dd>${esc(x.value)}<div class="tag">${esc(x.why)}</div></dd>`).join("")}</dl></details>` : "";
    const own = Boolean(n.existing) || (n.problem && !n.provider);
    return `<form class="stack-editor" data-form="need" data-need="${esc(n.role)}">
      <label class="check"><input type="radio" name="how" value="recipe" ${own ? "" : "checked"}> Let Differently create it</label>
      <div class="stack-how" data-how="recipe" ${own ? "hidden" : ""}>${providers}${settable.map(field).join("") || (n.overrides || []).map(field).join("") || `<p class="tag">Nothing to adjust here.</p>`}${fixed}</div>
      <label class="check"><input type="radio" name="how" value="existing" ${own ? "checked" : ""}> Use one I already run</label>
      <div class="stack-how" data-how="existing" ${own ? "" : "hidden"}>
        <div class="stack-field"><label for="need-existing">Where its address is</label>
          <input id="need-existing" value="${esc(n.existing || "")}" placeholder="secret:${esc(s.name)}-${esc(n.role)}-url" spellcheck="false" autocapitalize="off" autocomplete="off">
          <small>A credential reference: ${reference}. Never the address or the password itself. Differently creates nothing for this need and only checks that it answers.</small></div>
      </div>
      <div class="cloud-actions"><button class="primary" type="submit">Save to the setup file</button>
        <button type="button" data-act="need-defaults" data-need="${esc(n.role)}">Back to the profile's choice</button>
        <button type="button" data-act="cancel">Cancel</button></div>
    </form>`;
  }

  function needRow(s, n, u) {
    const title = NEED_NAMES[n.type] || n.role;
    const editing = u.editing === "need:" + n.role;
    const set = (n.overrides || []).filter((o) => o.set).map((o) => o.name);
    const how = n.existing ? `Yours: <code>${esc(n.existing)}</code>` : set.length ? `Adjusted: ${esc(set.join(", "))}` : "";
    return `<li class="stack-need"><div class="stack-need-line"><strong>${esc(title)}</strong>
        <div><div>${esc(n.summary)}</div>
          ${n.reason && !n.existing ? `<div class="tag">${esc(n.reason)}</div>` : ""}
          ${how ? `<div class="tag">${how}</div>` : ""}
          ${n.problem ? `<div class="warn">${esc(n.problem)}</div>` : ""}</div>
        ${editing ? "" : `<button type="button" data-act="edit" data-what="need:${esc(n.role)}" aria-label="Change ${esc(title)}">Change</button>`}</div>
      ${editing ? needEditor(s, n) : ""}</li>`;
  }

  // textRow is one line of the entry with Change beside it.
  function textRow(label, what, value, u, help, placeholder) {
    if (u.editing === what) {
      return `<dt><label for="stack-text">${esc(label)}</label></dt><dd><form class="cloud-actions" data-form="text" data-what="${esc(what)}">
        <input id="stack-text" value="${esc(value)}" placeholder="${esc(placeholder || "")}" spellcheck="false" autocapitalize="off" autocomplete="off">
        <button class="primary" type="submit">Save</button><button type="button" data-act="cancel">Cancel</button></form>
        ${help ? `<div class="tag">${help}</div>` : ""}</dd>`;
    }
    return `<dt>${esc(label)}</dt><dd>${value ? esc(value) : `<span class="warn">not answered</span>`} <button type="button" class="link" data-act="edit" data-what="${esc(what)}" aria-label="Change ${esc(label)}">Change</button></dd>`;
  }

  function secrets(s, u) {
    if (!s.secrets?.length) return `<p class="tag">This stack names no secrets.</p>`;
    const rows = s.secrets.map((x) => {
      const what = "secret:" + x.key;
      let from = x.source === "reference" || x.source === "unset" ? (x.from && x.source === "reference" ? `<code>${esc(x.from)}</code>` : `<span class="off">${esc(x.from || "not set")}${x.optional ? " (optional)" : ""}</span>`) : esc(x.from);
      if (x.problem) from = `<span class="warn">${esc(x.problem)}</span>`;
      const can = x.source === "reference" || x.source === "unset";
      if (u.editing === what) {
        from = `<form class="cloud-actions" data-form="text" data-what="${esc(what)}">
          <input id="stack-text" aria-label="Where ${esc(x.key)} is" value="${esc(x.source === "reference" ? x.from : "")}" placeholder="secret:${esc(s.name)}-${esc(x.key.toLowerCase().replaceAll("_", "-"))}" spellcheck="false" autocapitalize="off" autocomplete="off">
          <button class="primary" type="submit">Save</button><button type="button" data-act="cancel">Cancel</button></form>
          <div class="tag">A credential reference: ${reference}. Never the value.</div>`;
      } else if (can) {
        from += ` <button type="button" class="link" data-act="edit" data-what="${esc(what)}" aria-label="Change where ${esc(x.key)} comes from">Change</button>`;
      }
      return `<tr><td><code>${esc(x.key)}</code></td><td>${from}</td><td>${x.services?.length ? esc(x.services.join(", ")) : "—"}</td></tr>`;
    }).join("");
    return `<div class="scroll"><table><tr><th>Key</th><th>Comes from</th><th>Read by</th></tr>${rows}</table></div>
      <p class="tag">Where each value comes from and which services read it. A value is never shown here and never written to the setup file.</p>`;
  }

  function items(list) {
    return `<ul>${list.map((i) => `<li>${esc(i.what)}${i.billed ? ` <span class="tag">billed while it exists</span>` : ""}${i.detail ? `<div class="tag">${esc(i.detail)}</div>` : ""}</li>`).join("")}</ul>`;
  }

  function review(s, u) {
    const p = u.plan;
    if (!p) return "";
    const refused = p.refusals.length > 0;
    const nothing = !refused && p.new.length + p.changes.length + p.restarts.length === 0;
    const part = (title, list, body) => list.length ? `<h4>${esc(title)} (${list.length})</h4>${body}` : "";
    const billed = p.new.filter((i) => i.billed).length;
    const stale = u.planFor !== s.digest;
    return `<section class="stack-review" aria-label="Review of ${esc(s.name)}"><h3>Review</h3>
      ${refused ? `<div class="notice stack-refused"><strong>This cannot be applied yet.</strong><ul>${p.refusals.map((r) => `<li>${esc(r.problem)} <span class="stack-fix">${esc(r.fix)}</span></li>`).join("")}</ul></div>` : ""}
      ${nothing ? `<p>Nothing to do: the stack is already as the setup file says.</p>` : ""}
      ${part(`What will be created${billed ? `, ${billed} billed` : ""}`, p.new, items(p.new))}
      ${part("What changes", p.changes, items(p.changes))}
      ${part("What restarts", p.restarts, items(p.restarts))}
      ${part("What cannot be undone", p.irreversible, `<ul class="stack-forever">${p.irreversible.map((x) => `<li>${esc(x)}</li>`).join("")}</ul>`)}
      <details class="stack-more"><summary>The engine's own output</summary><pre>${esc(p.raw || "It printed nothing.")}</pre></details>
      ${stale ? `<p class="warn">The setup file changed since this review. Review again.</p>` : ""}
      ${refused || nothing || stale ? "" : `${p.irreversible.length ? `<label class="check"><input type="checkbox" data-understood> I have read what cannot be undone.</label>` : ""}
        <p class="cloud-actions"><button type="button" class="primary" data-act="apply" ${p.irreversible.length ? "disabled" : ""}>Apply</button>
        <span class="tag">Runs exactly what is listed here, in this order: ${esc(p.steps.filter((x) => !x.skip).map((x) => x.title.toLowerCase()).join(", "))}.</span></p>`}
    </section>`;
  }

  const STEP = { pending: "not started", running: "running…", done: "done", failed: "failed", skipped: "not needed" };
  function progress(s) {
    const r = s.run;
    if (!r) return "";
    const head = r.state === "running" ? "Applying…" : r.state === "done" ? "Applied." : "Stopped.";
    const stop = r.stopped;
    return `<section class="stack-run" aria-label="Apply of ${esc(s.name)}" aria-live="polite"><h3>${head}</h3>
      <ol class="stack-steps">${r.steps.map((x) => `<li class="${esc(x.state)}"><strong>${esc(x.title)}</strong> <span class="stack-state">${esc(STEP[x.state] || x.state)}</span>${x.detail ? `<div class="tag">${esc(x.detail)}</div>` : ""}</li>`).join("")}</ol>
      ${stop ? `<div class="notice stack-refused"><strong>${stop.title ? `Stopped at ${esc(stop.title.toLowerCase())}.` : "It did not start."}</strong> ${esc(stop.problem)} <span class="stack-fix">${esc(stop.fix || "")}</span>
        ${stop.title ? `<div>The steps after it did not start.</div>` : ""}
        ${r.stillRunning?.length ? `<div>Still running: ${esc(r.stillRunning.join("; "))}.</div>` : ""}</div>` : ""}
    </section>`;
  }

  function stack(s) {
    const u = of(s.name);
    if (s.problem) {
      return `<article class="stack" data-stack="${esc(s.name)}"><h2>${esc(s.name)}</h2><div class="notice"><strong>This entry cannot be used as written.</strong> ${esc(s.problem)}</div></article>`;
    }
    const busy = s.run?.state === "running";
    const targets = state.targets.some((t) => t.name === s.target) ? state.targets : [{ name: s.target }, ...state.targets];
    const inputs = (s.inputs || []).map((i) => textRow(i.name, "input:" + i.name, i.value, u, esc(i.help || ""))).join("");
    return `<article class="stack" data-stack="${esc(s.name)}">
      <h2>${esc(s.name)} <span class="tag">${esc(s.status || "")}</span></h2>
      ${s.sample ? `<div class="notice"><strong>Sample data.</strong> The recipes, the review and the apply below are made up to try this page: nothing is created. Changes are still written to the setup file.</div>` : ""}
      ${s.note ? `<div class="notice">${esc(s.note)}</div>` : ""}
      ${s.update ? `<p class="stack-update"><strong>Update available: ${esc(s.update.version)}.</strong> ${esc(s.update.note || "")}
        <button type="button" data-act="update" data-version="${esc(s.update.version)}" ${busy ? "disabled" : ""}>Set the version and review</button>
        <span class="tag">Nothing is applied until you have reviewed it.</span></p>` : ""}
      <dl class="facts stack-facts">
        <dt>Release</dt><dd><code>${esc(s.release || "not set")}</code></dd>
        ${textRow("Version", "version", s.version, u, "The release's version, such as 0.18.46.")}
        <dt><label for="target-${esc(s.name)}">Target</label></dt><dd><select id="target-${esc(s.name)}" data-choose="target">${targets.map((t) => `<option value="${esc(t.name)}" ${t.name === s.target ? "selected" : ""}>${esc(t.name || "not set")}</option>`).join("")}</select>
          <span class="tag">${s.targetDetail ? esc(s.targetDetail) : `<span class="warn">not one of this setup file's targets</span>`}</span></dd>
        <dt>Profile</dt><dd><span role="radiogroup" aria-label="Profile" class="cloud-actions">${(s.profiles || []).map((p) => `<label class="check"><input type="radio" name="profile-${esc(s.name)}" data-choose="profile" value="${esc(p)}" ${p === s.profile ? "checked" : ""}> ${esc(p)}</label>`).join("")}</span></dd>
        ${inputs}
      </dl>
      <h3>Needs</h3>
      ${s.needs?.length ? `<ul class="stack-needs">${s.needs.map((n) => needRow(s, n, u)).join("")}</ul>` : `<p class="tag">The setup file names none. Each need then gets the profile's recipe.</p>`}
      <h3>Secrets</h3>
      ${secrets(s, u)}
      <p class="cloud-actions"><button type="button" class="primary" data-act="review" ${busy ? "disabled" : ""}>Review</button>
        <span class="tag" role="status" data-status>${esc(u.status || "")}</span></p>
      ${review(s, u)}${progress(s)}
      <p class="tag">Written in <code>${esc(s.file)}:${esc(s.line)}</code>. Commit it to keep these choices.</p>
    </article>`;
  }

  function show() {
    if (!state.file) {
      box.innerHTML = `<div class="notice"><strong>No installation is open.</strong> <a href="#installation">Open a setup file or start an installation</a> to see its stacks.</div>`;
      return;
    }
    if (state.problem) {
      box.innerHTML = `<div class="notice"><strong>The setup file could not be read.</strong> ${esc(state.problem)}</div>`;
      return;
    }
    if (!state.stacks.length) {
      box.innerHTML = `<p><code>${esc(state.file)}</code> has no <code>stacks</code> yet.</p>
        <p class="tag">A stack is a group of services deployed from a Helm chart, such as OpenWork. Add an entry under <code>stacks</code> naming its release, version, target and profile; it then appears here, filled in.</p>`;
      return;
    }
    box.innerHTML = state.stacks.map(stack).join("");
    for (const s of state.stacks) if (s.run?.state === "running") watch(s.name);
  }

  const find = (name) => state.stacks.find((s) => s.name === name);

  // write sends one or more keys of a stack's entry to the setup file.
  async function write(name, changes, done) {
    const s = find(name), u = of(name);
    try {
      const out = await call("/local/stacks/set", { stack: name, digest: s.digest, changes });
      state = out.state;
      u.editing = null;
      u.status = `Wrote ${out.written}.`;
      show();
      if (done) await done();
    } catch (e) {
      u.status = e.message;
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
    if (!b) return;
    const name = b.closest("[data-stack]").dataset.stack;
    const u = of(name);
    const act = b.dataset.act;
    if (act === "edit") { u.editing = b.dataset.what; u.status = ""; show(); box.querySelector("#stack-text, .stack-editor input")?.focus(); }
    if (act === "cancel") { u.editing = null; show(); }
    if (act === "review") doReview(name);
    if (act === "update") write(name, [{ path: ["version"], value: b.dataset.version }], () => doReview(name));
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
      } catch (err) { u.status = err.message; u.plan = null; show(); }
    }
  });

  box.addEventListener("change", (e) => {
    const t = e.target;
    const article = t.closest("[data-stack]");
    if (!article) return;
    const name = article.dataset.stack;
    if (t.dataset.choose) write(name, [{ path: [t.dataset.choose], value: t.value }]);
    if (t.name === "how") for (const d of t.form.querySelectorAll("[data-how]")) d.hidden = d.dataset.how !== t.value;
    if ("understood" in t.dataset) article.querySelector("[data-act=apply]").disabled = !t.checked;
  });

  box.addEventListener("submit", (e) => {
    e.preventDefault();
    const form = e.target;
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
    if (form.querySelector("input[name=how]:checked").value === "existing") {
      write(name, [{ path: ["needs", role, "existing"], value: form.querySelector("#need-existing").value.trim() }]);
      return;
    }
    const changes = n.existing ? [{ path: ["needs", role, "existing"], value: null }] : [];
    const provider = form.querySelector("#need-provider");
    if (provider && provider.value !== (n.provider || n.providerDefault)) {
      changes.push({ path: ["needs", role, "provider"], value: provider.value });
    } else {
      for (const input of form.querySelectorAll("[data-override]")) {
        const o = n.overrides.find((x) => x.name === input.dataset.override);
        const value = o.type === "boolean" ? input.checked : o.type === "integer" ? Number(input.value) : input.value;
        if (value !== o.value) changes.push({ path: ["needs", role, o.name], value });
      }
    }
    if (changes.length) write(name, changes); else { of(name).editing = null; show(); }
  });

  return {
    async open() {
      try { state = await call("/local/stacks"); show(); } catch (e) { box.innerHTML = `<p class="error">${esc(e.message)}</p>`; }
    },
  };
}
