export function createStorageView({ call, esc, table, status, when, bytes, metadata, me, can }) {
  const state = { project: "", pool: "", status: "", workspace: "", compute: "", selected: "", cursor: "", placement: null };
  const wording = { keep: "Keep writable home", move: "Move writable home", "read-only-copy": "Maintain read-only copy" };

  const project = () => me().projectId || state.project;
  const query = () => project() ? "?projectId=" + encodeURIComponent(project()) : "";
  const path = (id, suffix = "") => "/v1/storage/allocations/" + encodeURIComponent(id) + suffix + query();

  function usage(value) {
    return [value.logicalBytes, value.retainedBytes, value.reservedBytes, value.replicaBytes, value.oldCopyBytes,
      value.uploadedBytes, value.downloadedBytes, value.migratedBytes].map(bytes);
  }

  async function render() {
    const filters = `<form id="storage-filter">
      ${me().projectId ? "" : `<label for="storage-project">Project ID</label><input id="storage-project" name="project" value="${esc(state.project)}" required>`}
      <label for="storage-pool">Pool</label><input id="storage-pool" name="pool" value="${esc(state.pool)}">
      <label for="storage-status">Status</label><select id="storage-status" name="status">
        ${["", "active", "released", "expired", "purging", "purged"].map((s) => `<option value="${s}" ${state.status === s ? "selected" : ""}>${s || "All"}</option>`).join("")}
      </select><button>Filter allocations</button></form>`;
    let out = "<h1>Storage</h1>" + filters;
    try {
      const pools = await call("GET", "/v1/storage/pools");
      out += "<h2>Storage pools</h2>" + table(
        ["Pool", "Provider", "Region", "Residency", "Ownership", "Placement", ""],
        pools.items.map((p) => [
          esc(p.name), esc(p.provider), esc(p.region), esc((p.residency || []).join(", ")), esc(p.ownership),
          p.enabled ? "Enabled" : "Disabled",
          can("admin") ? `<button data-storage-verify="${esc(p.name)}">Verify runtime</button>` : "",
        ]));
    } catch (error) {
      return out + `<p class="bad" role="status">${esc(error.message)}</p>`;
    }
    if (!project()) return out;
    out += `<h2>Storage placement</h2>
      <form id="storage-placement">
        <label for="storage-placement-pool">Requested pool</label><input id="storage-placement-pool" name="pool" value="${esc(state.placement?.pool)}">
        <label for="storage-placement-regions">Allowed regions</label><input id="storage-placement-regions" name="regions" value="${esc(state.placement?.regions?.join(", "))}">
        <label for="storage-placement-residency">Residency labels</label><input id="storage-placement-residency" name="residency" value="${esc(state.placement?.residency?.join(", "))}">
        <label for="storage-placement-user-region">User region preference</label><input id="storage-placement-user-region" name="userRegion" value="${esc(state.placement?.userRegion)}">
        <button>Preview storage placement</button>
      </form>`;
    if (state.placement) out += await renderPlacement();
    const listQuery = new URLSearchParams({ projectId: project(), pool: state.pool, status: state.status, cursor: state.cursor });
    const [list, totals] = await Promise.all([
      call("GET", "/v1/storage/allocations?" + listQuery),
      call("GET", "/v1/storage/usage" + query()),
    ]);
    out += "<h2>Project usage</h2><p>Byte limit " + (totals.maxBytes ? bytes(totals.maxBytes) : "Unlimited") + "</p>" +
      table(["Logical", "Retained versions", "Reserved", "Read-only copies", "Former homes", "Uploaded", "Downloaded", "Copied"], [usage(totals.usage)]);
    out += "<h2>Allocations</h2>" + table(
      ["Allocation", "Status", "Home", "Limit", "Retention", "Expires", "Last verified save", "Workspace", "Metadata", ""],
      list.items.map((a) => [
        `<code>${esc(a.id)}</code>`, status(a.status), `${esc(a.home.name)} in ${esc(a.home.region)}`,
        bytes(a.maxBytes), esc(a.retention), when(a.expiresAt), when(a.lastVerifiedAt), esc(a.workspaceId), metadata(a.metadata),
        `<button data-storage-get="${esc(a.id)}">Details</button>`,
      ]));
    if (list.nextCursor) out += `<button data-storage-page="${esc(list.nextCursor)}">Next page</button>`;
    if (state.cursor) out += '<button data-storage-page="">First page</button>';
    if (state.selected) out += await renderAllocation(state.selected);
    if (can("sandboxes:write") && can("sandboxes:read")) out += `<h2>Workspace locality</h2>
      <form id="storage-locality">
        <label for="locality-workspace">Workspace ID</label><input id="locality-workspace" name="workspace" value="${esc(state.workspace)}" required>
        <label for="locality-compute">Execution pool</label><input id="locality-compute" name="compute" value="${esc(state.compute)}" required>
        <button>Preview locality</button>
      </form>` + (state.workspace && state.compute ? await renderLocality() : "");
    return out;
  }

  async function renderPlacement() {
    try {
      const p = await call("POST", "/v1/storage/preview", { ...state.placement, projectId: project() });
      return `<p role="status">${p.selected ? `Selected ${esc(p.selected.pool.name)}` : "No eligible storage pool."}</p>`
        + table(["Pool", "Region", "Decision"], p.candidates.map((c) => [
          esc(c.pool.name), esc(c.pool.region), c.eligible ? "Eligible" : esc((c.reasons || []).join(", ")),
        ]));
    } catch (error) {
      return `<p class="bad" role="status">${esc(error.message)}</p>`;
    }
  }

  async function renderAllocation(id) {
    try {
      const a = await call("GET", path(id));
      const versions = await call("GET", path(id, "/versions"));
      const op = a.operation ? `<h3>Copy operation</h3><p role="status">${esc(a.operation.kind)} ${esc(a.operation.status)}
        ${esc(a.operation.source)} → ${esc(a.operation.destination)} ${esc(a.operation.error)}</p>` : "";
      return `<h2>Allocation <code>${esc(id)}</code></h2>`
        + table(["Logical", "Retained versions", "Reserved", "Read-only copies", "Former homes", "Uploaded", "Downloaded", "Copied"], [usage(a.usage)])
        + op + "<h3>File versions</h3>"
        + table(["Version", "Status", "Bytes", "Verified at"], versions.items.map((v) => [esc(v.id), esc(v.status), bytes(v.bytes), when(v.committedAt)]))
        + "<h3>Copies</h3>"
        + table(["Copy", "Pool", "Kind", "Version", "Freshness", "Verified at", "Bytes", ""], (a.copies || []).map((c) => [
          esc(c.id), esc(c.pool.name), esc(c.kind), esc(c.versionId),
          c.deleting ? "Deleting" : c.kind === "replica" ? (c.versionId === a.currentVersion ? "Current" : "Earlier version") : "Former home",
          when(c.verifiedAt), bytes(c.bytes),
          can("storage:write") && !c.deleting ? `<button data-storage-delete-copy="${esc(c.id)}">Delete copy</button>` : "",
        ]));
    } catch (error) {
      return `<p class="bad" role="status">${esc(error.message)}</p>`;
    }
  }

  async function renderLocality() {
    try {
      const ws = await call("GET", "/v1/workspaces/" + encodeURIComponent(state.workspace) + query());
      const p = await call("POST", "/v1/sandboxes/preview", {
        projectId: project(), workspaceId: state.workspace, placement: { allowedPools: [state.compute] },
      });
      const locality = p.storageLocality;
      if (!locality) return `<p role="status">${esc(p.refusal?.message || "No eligible compute placement.")}</p>`;
      return `<p>Compute region ${esc(locality.computeRegion)} · Storage region ${esc(locality.storageRegion)}
        · Cross-region access ${answer(locality.crossRegion)} · Cross-cloud access ${answer(locality.crossCloud)}</p>`
        + table(["Choice", "Storage pool", "Availability", ""], locality.options.map((o) => [
          wording[o.mode], esc(o.pool.name), o.eligible ? "Available" : esc((o.reasons || []).join(", ")),
          o.eligible && o.mode !== "keep" && can("storage:write")
            ? `<button data-storage-copy-mode="${esc(o.mode)}" data-storage-id="${esc(ws.storageId)}" data-storage-target="${esc(o.pool.name)}">${wording[o.mode]}</button>` : "",
        ]));
    } catch (error) {
      return `<p class="bad" role="status">${esc(error.message)}</p>`;
    }
  }

  function answer(value) { return value === undefined ? "Unknown" : value ? "Yes" : "No"; }

  function submit(form) {
    const fields = new FormData(form);
    if (form.id === "storage-filter") {
      Object.assign(state, { project: fields.get("project")?.trim() || "", pool: fields.get("pool").trim(),
        status: fields.get("status"), cursor: "", selected: "" });
      return true;
    }
    if (form.id === "storage-placement") {
      const split = (name) => fields.get(name).split(",").map((v) => v.trim()).filter(Boolean);
      state.placement = { pool: fields.get("pool").trim(), regions: split("regions"), residency: split("residency"),
        userRegion: fields.get("userRegion").trim() };
      return true;
    }
    if (form.id === "storage-locality") {
      Object.assign(state, { workspace: fields.get("workspace").trim(), compute: fields.get("compute").trim() });
      return true;
    }
    return false;
  }

  async function click(data) {
    if (data.storageVerify) {
      const out = await call("POST", "/v1/storage/pools/" + encodeURIComponent(data.storageVerify) + "/verify");
      return `Verified ${esc(out.pool)} at ${when(out.verifiedAt)}.`;
    }
    if (data.storageGet) { state.selected = data.storageGet; return ""; }
    if ("storagePage" in data) { state.cursor = data.storagePage; return ""; }
    if (data.storageDeleteCopy) {
      await call("DELETE", path(state.selected, "/copies/" + encodeURIComponent(data.storageDeleteCopy)));
      return "Scheduled copy cleanup.";
    }
    if (data.storageCopyMode) {
      const migration = data.storageCopyMode === "move";
      const opts = migration ? { pool: data.storageTarget, sourceRetention: "retain" } : { pool: data.storageTarget };
      const op = await call("POST", path(data.storageId, migration ? "/migrations" : "/replicas"), opts,
        { "Idempotency-Key": crypto.randomUUID() });
      state.selected = data.storageId;
      return `Started ${esc(op.kind)} ${esc(op.id)}.`;
    }
    return null;
  }

  return { render, submit, click };
}
