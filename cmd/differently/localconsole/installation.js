// The Installation page: open a differently.yaml (or its folder) by its path,
// pick a recent one, start one as `differently init` does, and, for a
// managed installation, move it to a folder. The server reads and writes only the
// setup file.
import { stacksEditor } from "./stacks.js";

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
      s.stale ? `<span class="warn">stale, older than the setup file</span>` : "current", esc(new Date(s.at).toLocaleString())]));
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

  // A setup file is known by its folder: the path is the detail under it.
  const folderOf = (file) => { const parts = file.split(/[\\/]/).filter(Boolean); return parts.at(-2) || parts.at(-1) || file; };

  function showOpen(r) {
    const p = r.installation;
    const move = p.managed ? `<form id="installation-move" class="cloud-actions">
        <label>Move to a folder<input id="move-dir" required placeholder="~/code/my-infra" spellcheck="false" autocapitalize="off"></label>
        <button type="submit">Move</button></form>` : "";
    const targets = r.targets?.length
      ? table(["Target"], r.targets.map((t) => [esc(t)]))
      : `<p class="tag">This file names no cloud or cluster yet. Add a target to <code>differently.yaml</code> to preview its Terraform. <a href="https://different-ai.github.io/differently/docs/guides/infrastructure-file/" target="_blank" rel="noreferrer">See an example target</a></p>`;
    box.innerHTML = `<ul class="file-list"><li><div><strong>${esc(folderOf(p.file))}</strong><small>${esc(p.file)}</small></div>
        <button type="button" class="btn btn-small" id="installation-close">Open another</button></li></ul>
      ${p.managed ? `<div class="notice"><strong>Kept in Differently's own folder.</strong> This copy is not under version control. Move it to a folder of yours to commit it.</div>` : ""}
      ${state.pinned ? `<p class="tag">Setup file shows <code>${esc(state.pinned)}</code>, named with <code>-f</code>.</p>` : ""}
      ${(r.problems || []).map((w) => `<div class="notice"><strong>Problem.</strong> ${esc(w)}</div>`).join("")}
      <h2>Where it deploys</h2>
      ${targets}
      ${r.targets?.length ? `<button type="button" id="preview-terraform">Preview Terraform</button>
        <p class="tag">Writes the Terraform files on this machine so you can read them. It creates nothing in the cloud.</p>
        <div id="terraform-preview"></div>` : ""}
      <details class="setting-options"><summary>Generated files and storage</summary>
        ${renderRows(r)}
        <p class="tag">Output folder <code>${esc(p.cache)}</code></p>
      </details>
      ${(r.warnings || []).map((w) => `<p class="tag warn">${esc(w)}</p>`).join("")}
      <p class="cloud-actions"><a href="/settings/setup-file">Compare it with the server</a></p>
      ${move ? `<details class="setting-options"><summary>Move this setup file</summary>${move}</details>` : ""}<p id="installation-status" role="status"></p>
      <h2>Applications in this setup file</h2>
      <p class="tag">Configure an application, such as OpenWork, and review its Helm changes before deployment. Each one says what runs of it now, read from where it runs without changing anything. The setup file calls each one a stack.</p>
      <div id="stacks-body"><p class="tag">Reading…</p></div>`;
    stacksEditor(box.querySelector("#stacks-body"), { live: true }).open();
    box.querySelector("#installation-close").addEventListener("click", async () => { state = await call("/local/installation/close", {}); show(); });
    const preview = box.querySelector("#preview-terraform");
    preview?.addEventListener("click", () => previewTerraform(preview, p.file));
    const form = box.querySelector("#installation-move");
    if (form) form.addEventListener("submit", (e) => { e.preventDefault(); act("/local/installation/move", { dir: box.querySelector("#move-dir").value }); });
  }

  function showPicker() {
    const recent = state.recent.length
      ? `<h2>Recently opened</h2><ul class="file-list">${state.recent.map((p) => `<li><div><strong>${esc(folderOf(p.file))}</strong>
          <small>${esc(p.file)}${p.managed ? " · kept in Differently's own folder" : ""}</small></div>
          <button type="button" class="btn btn-small" data-dir="${esc(p.file)}" aria-label="Open ${esc(folderOf(p.file))}">Open</button></li>`).join("")}</ul>`
      : `<div class="empty-card"><strong>No setup file opened yet</strong>
          <p>Saving a plan from a project writes one for you. Open one you already have, or create an empty one, below.</p></div>`;
    box.innerHTML = `${recent}
      <h2>Open or create</h2>
      <details class="settings-choice" name="installation-choice"><summary>Open an existing setup file</summary>
      <form id="installation-open" class="cloud-actions"><label>differently.yaml or its folder<input id="open-dir" required placeholder="~/code/my-infra" spellcheck="false" autocapitalize="off"></label>
        <button class="primary" type="submit">Open</button></form>
      <p class="tag">Enter the full path on this machine. Opening only reads the file.</p></details>
      <details class="settings-choice" name="installation-choice"><summary>Create a setup file</summary>
      <form id="installation-init" autocomplete="off">
        <label class="check"><input type="radio" name="where" value="folder" checked> In a folder</label>
        <label class="check"><input type="radio" name="where" value="managed"> Use the local Differently folder</label>
        <label id="init-dir-label">Folder<input id="init-dir" placeholder="~/code/my-infra" spellcheck="false" autocapitalize="off"></label>
        <label id="init-name-label" hidden>Name<input id="init-name" placeholder="my-infra" spellcheck="false" autocapitalize="off"></label>
        <details class="setting-options"><summary>Cloud targets and discovery</summary>
        <label>Targets, one per line (optional)<textarea id="init-targets" rows="2" spellcheck="false" placeholder="gcp=gcp:my-project:us-central1"></textarea></label>
        <label class="check"><input type="checkbox" id="init-discover" aria-describedby="discover-note"> Suggest targets from my signed-in cloud accounts</label>
        <p id="discover-note" class="tag">Reads your signed-in accounts to suggest targets. You can add targets later.</p></details>
        <div class="cloud-actions"><button class="primary" type="submit">Create setup file</button></div>
        <p class="tag">Creates <code>differently.yaml</code> on this machine. Nothing is deployed.</p>
      </form></details><p id="installation-status" role="status"></p>`;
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
  };
}
