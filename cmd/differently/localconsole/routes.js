// The local console's addresses. Every screen and every step has one path, so
// it can be linked, reloaded and reached with Back and Forward. The server
// keeps the same list (console_pages.go) to choose the document for a path,
// and docs/guides/local-console.md lists it for people.
const part = encodeURIComponent;

export const paths = {
  summary: "/", start: "/tour", projects: "/projects", launch: "/sandboxes/new",
  machine: "/machine", cloud: "/cloud", "cloud-secrets": "/cloud/secrets",
  installation: "/settings/installation", "setup-file": "/settings/setup-file",
  providers: "/providers/setup", demos: "/demos", plans: "/plans",
};

// A project's tabs after Overview, which is the project's own path.
export const projectViews = ["configuration", "deployments", "health", "costs", "activity"];

// A project, one of its tabs, or its sandboxes when view is "sandboxes".
export const projectPath = (id, view) => "/projects/" + part(id) + (view ? "/" + view : "");
// Create sandbox, in a project when one is named.
export const sandboxPath = project => project ? projectPath(project, "sandboxes") + "/new" : paths.launch;
// Project setup: a new project, or Add to project, at a start and one of its steps.
export function setupPath(project, start, step) {
  return (project ? projectPath(project, "add") : "/projects/new") + (start ? "/" + start + (step ? "/" + step : "") : "");
}
// A project's plan is named by the project and the plan; a plan nothing owns, by its file.
export const planPath = plan => plan.project
  ? projectPath(plan.project.projectId, "plans") + "/" + part(plan.name)
  : paths.plans + "?" + new URLSearchParams({ file: plan.file });

function parts(pathname) {
  try { return pathname.split("/").slice(1).map(decodeURIComponent); } catch { return [""]; }
}

// The screen of the main document a path names: its page, and the project and
// view when it has them. Undefined for another document's path.
export function screen(pathname) {
  const page = Object.keys(paths).find(id => paths[id] === pathname);
  if (page) return ["providers", "demos", "plans"].includes(page) ? undefined : { page };
  const [root, project, view, action, ...more] = parts(pathname);
  if (root !== "projects" || !project || project === "new" || more.length) return;
  if (view === undefined) return { page: "projects", project };
  if ((view === "sandboxes" || projectViews.includes(view)) && action === undefined) return { page: "projects", project, view };
  if (view === "sandboxes" && action === "new") return { page: "launch", project };
}

// What a project setup path names: the project, the start and step of setup,
// or a saved plan by its name or its file.
export function setupRoute(pathname, search = "") {
  const [root, second, third, ...rest] = parts(pathname);
  if (root === "plans" && second === undefined) {
    const file = new URLSearchParams(search).get("file");
    return file ? { plan: file } : { open: true };
  }
  if (root !== "projects" || !second) return;
  if (second === "new") return { start: third, step: rest[0] };
  if (third === "plans" && rest.length === 1) return { project: second, plan: rest[0] };
  if (third === "add") return { project: second, start: rest[0], step: rest[1] };
}

// The path of an address from before screens had paths, such as /#projects?project=ID.
export function fromHash(hash) {
  const [page, search] = hash.slice(1).split("?");
  const query = new URLSearchParams(search);
  const project = query.get("project");
  if (page === "projects" && project) return projectPath(project, query.get("view") === "sandboxes" ? "sandboxes" : "");
  if (page === "launch") return sandboxPath(project);
  return Object.hasOwn(paths, page) && screen(paths[page]) ? paths[page] : undefined;
}

// The main document draws its own screens without loading again. Its script
// gives the function that draws; every other document just loads the address.
let draw;
export function onVisit(fn) { draw = fn; }
// drawsHere says whether visit draws href in this document, without loading.
export function drawsHere(href) {
  const url = new URL(href, location.href);
  return Boolean(draw) && url.origin === location.origin && Boolean(screen(url.pathname));
}
export function visit(href, { replace = false } = {}) {
  const url = new URL(href, location.href);
  if (!drawsHere(url.href)) {
    if (replace) location.replace(url.href); else location.assign(url.href);
    return;
  }
  const same = url.pathname + url.search === location.pathname + location.search;
  history[replace || same ? "replaceState" : "pushState"](null, "", url.pathname + url.search);
  if (!same) scrollTo(0, 0);
  draw();
}
