// The Installation page: open a differently.yaml (or its folder) by its path,
// pick a recent one, start one as `differently init` does, and, for a
// managed installation, move it to a folder. The server reads and writes only the
// setup file.
export function installationPage({ esc, table }) {
  const box = document.querySelector("#installation-body");
  let state = null;

  async function call(path, body) {
    const res = await fetch(path, body === undefined ? {} : { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
    const out = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(out.problem || res.statusText);
    return out;
  }

  function renderRows(r) {
    if (!r.render?.length) return `<p class="tag">Rendered output: ${esc(r.renderNote || "none")}</p>`;
    return table(["Rendered target", "State", "Written"], r.render.map((s) => [`<code>${esc(s.target)}</code>`,
      s.stale ? `<span class="warn">stale: older than the setup file</span>` : "current", esc(new Date(s.at).toLocaleString())]));
  }

  async function previewTerraform(button, file) {
    const output = box.querySelector("#terraform-preview");
    button.disabled = true;
    output.textContent = "Generating preview…";
    try {
      const preview = await call("/local/installation/terraform");
      if (preview.file !== file) throw new Error("The open installation changed. Reopen Installation to preview its targets.");
      const entries = Object.entries(preview.files);
      output.innerHTML = entries.map(([name, content]) =>
        `<details><summary><code>${esc(name)}</code></summary><pre tabindex="0">${esc(content)}</pre></details>`
      ).join("") || "Add a cluster target to differently.yaml to preview its Terraform files.";
    } catch (e) {
      output.textContent = e.message;
    } finally {
      button.disabled = false;
    }
  }

  function showOpen(r) {
    const p = r.installation;
    const move = p.managed ? `<form id="installation-move" class="cloud-actions">
        <label>Move to a folder<input id="move-dir" required placeholder="~/code/my-infra" spellcheck="false" autocapitalize="off"></label>
        <button type="submit">Move</button></form>` : "";
    const targets = r.targets?.length
      ? table(["Target"], r.targets.map((t) => [esc(t)]))
      : `<p class="tag">To preview Terraform, add a cloud target to <code>differently.yaml</code>. <a href="https://different-ai.github.io/differently/docs/guides/infrastructure-file/" target="_blank" rel="noreferrer">See an example target</a></p>`;
    box.innerHTML = `<p><code>${esc(p.file)}</code></p>
      ${p.managed ? `<div class="notice"><strong>Managed by Differently.</strong> This copy is not under version control. Move it to a folder to commit it.</div>` : ""}
      ${state.pinned ? `<p class="tag">Setup file shows <code>${esc(state.pinned)}</code>, named with <code>-f</code>.</p>` : ""}
      ${(r.problems || []).map((w) => `<div class="notice"><strong>Problem.</strong> ${esc(w)}</div>`).join("")}
      ${targets}
      ${r.targets?.length ? `<button type="button" id="preview-terraform">Preview Terraform</button>
        <p class="tag">Read the files that <code>differently cloud render</code> would write. This preview stays local and does not deploy anything.</p>
        <div id="terraform-preview"></div>` : ""}
      ${renderRows(r)}
      <p class="tag">Generated output goes to <code>${esc(p.cache)}</code>, never into the setup folder.</p>
      ${(r.warnings || []).map((w) => `<p class="tag warn">${esc(w)}</p>`).join("")}
      <p class="cloud-actions"><a href="#stacks">Configure application stacks</a> <a href="#setup-file">Compare server settings</a> <button type="button" id="installation-close">Open another installation</button></p>
      ${move}<p id="installation-status" role="status"></p>`;
    box.querySelector("#installation-close").addEventListener("click", async () => { state = await call("/local/installation/close", {}); show(); });
    const preview = box.querySelector("#preview-terraform");
    preview?.addEventListener("click", () => previewTerraform(preview, p.file));
    const form = box.querySelector("#installation-move");
    if (form) form.addEventListener("submit", (e) => { e.preventDefault(); act("/local/installation/move", { dir: box.querySelector("#move-dir").value }); });
  }

  function showPicker() {
    const recent = state.recent.length
      ? `<h2>Recent</h2><ul class="possible">${state.recent.map((p) => `<li><button type="button" class="link" data-dir="${esc(p.file)}"><code>${esc(p.file)}</code></button>${p.managed ? " <span class='tag'>managed</span>" : ""}</li>`).join("")}</ul>`
      : "";
    box.innerHTML = `<h2>Open an installation</h2>
      <form id="installation-open" class="cloud-actions"><label>differently.yaml or its folder<input id="open-dir" required placeholder="~/code/my-infra" spellcheck="false" autocapitalize="off"></label>
        <button class="primary" type="submit">Open</button></form>
      <p class="tag">Type the full path; the browser cannot hand a path to this page. The console checks the file and reports problems.</p>
      ${recent}
      <h2>Start a new installation</h2>
      <form id="installation-init" autocomplete="off">
        <label class="check"><input type="radio" name="where" value="folder" checked> In a folder</label>
        <label class="check"><input type="radio" name="where" value="managed"> Let Differently keep it in <code>${esc(state.managed)}</code> (not under version control)</label>
        <label id="init-dir-label">Folder<input id="init-dir" placeholder="~/code/my-infra" spellcheck="false" autocapitalize="off"></label>
        <label id="init-name-label" hidden>Name<input id="init-name" placeholder="my-infra" spellcheck="false" autocapitalize="off"></label>
        <label>Targets, one per line (optional)<textarea id="init-targets" rows="2" spellcheck="false" placeholder="gcp=gcp:my-project:us-central1"></textarea></label>
        <label class="check"><input type="checkbox" id="init-discover" aria-describedby="discover-note"> Suggest targets from my signed-in cloud accounts</label>
        <p id="discover-note" class="tag">Optional, read-only discovery uses your cloud CLIs. You can also enter targets yourself or add them later.</p>
        <div class="cloud-actions"><button class="primary" type="submit">Create setup file</button></div>
        <p class="tag">This writes <code>differently.yaml</code> locally. You can review the generated Terraform before deploying any cluster.</p>
      </form><p id="installation-status" role="status"></p>`;
    box.querySelector("#installation-open").addEventListener("submit", (e) => { e.preventDefault(); act("/local/installation/open", { dir: box.querySelector("#open-dir").value }); });
    for (const b of box.querySelectorAll("[data-dir]")) b.addEventListener("click", () => act("/local/installation/open", { dir: b.dataset.dir }));
    const managed = () => box.querySelector("input[name=where]:checked").value === "managed";
    for (const r of box.querySelectorAll("input[name=where]")) r.addEventListener("change", () => {
      box.querySelector("#init-dir-label").hidden = managed();
      box.querySelector("#init-name-label").hidden = !managed();
    });
    box.querySelector("#installation-init").addEventListener("submit", (e) => {
      e.preventDefault();
      const targets = box.querySelector("#init-targets").value.split("\n").map((s) => s.trim()).filter(Boolean);
      const body = { targets, discover: box.querySelector("#init-discover").checked };
      if (managed()) body.managed = box.querySelector("#init-name").value.trim();
      else body.dir = box.querySelector("#init-dir").value;
      act("/local/installation/init", body);
    });
  }

  async function act(path, body) {
    const status = box.querySelector("#installation-status");
    for (const b of box.querySelectorAll("button")) b.disabled = true;
    if (status) status.textContent = "Working…";
    try {
      const out = await call(path, body);
      state = out.state || out;
      show();
      const notes = (out.written ? [`Wrote ${out.written}.`] : []).concat(out.notes || []);
      if (notes.length) box.querySelector("#installation-status").textContent = notes.join(" ");
    } catch (e) {
      for (const b of box.querySelectorAll("button")) b.disabled = false;
      if (status) status.textContent = e.message;
    }
  }

  function show() { if (state.installation) showOpen(state.installation); else showPicker(); }

  return {
    async open() {
      try { state = await call("/local/installation"); show(); } catch (e) { box.innerHTML = `<p class="error">${esc(e.message)}</p>`; }
    },
    // hasInstallation says whether an installation is open, for the first screen.
    async hasInstallation() {
      try { state = await call("/local/installation"); return Boolean(state.installation || state.pinned); } catch { return true; }
    },
  };
}
