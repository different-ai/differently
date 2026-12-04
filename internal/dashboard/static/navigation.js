import { bindAskOpenWork } from "./ask-openwork.js";

// Both embedded pages use the same destinations when served by the CLI.
const groups = [
  ["", [["summary", "Summary", "home"]]],
  // Pages of their own in the local console; the built-in dashboard has neither.
  ["Get started", [["start", "Start here", "home"], ["environment", "Environment planner", "list", "", "/environment.html"], ["install", "Set up providers", "plus", "", "/install.html"], ["demos", "Try a sandbox", "play", "", "/demos.html"]]],
  ["Infrastructure", [["launch", "Launch sandbox", "box"], ["sandboxes", "Sandboxes", "box", "sandboxes:read"], ["workspaces", "Workspaces", "box", "sandboxes:read"], ["storage", "Storage", "server", "storage:read"], ["pools", "Pools", "server", "admin"], ["cloud", "Cloud resources", "cloud"], ["machine", "This machine", "monitor"]]],
  ["Monitoring", [["activity", "Live activity", "pulse", "sandboxes:read"], ["usage", "Usage", "chart", "usage:read"], ["audit", "Audit log", "list", "audit:read"]]],
  ["Administration", [["installation", "Installation", "list"], ["stacks", "Stacks", "server"], ["setup-file", "Setup file", "settings"], ["cloud-secrets", "Cloud secrets", "lock"], ["keys", "API keys", "key", "keys:write"], ["organizations", "Organizations", "users", "admin"], ["trust", "Trust report", "shield", "admin"]]],
];

export function hasScope(scopes, scope) {
  return scopes.includes("admin") || scopes.includes(scope) || (scope !== "admin" && scopes.includes("org:admin"));
}

export function navigationGroups(local, scopes) {
  return groups.map(([label, entries]) => {
    const items = [];
    for (const [id, title, glyph, scope, page] of entries) {
      const localPage = !scope && id !== "summary";
      if (id === "launch" && scopes.length && !(hasScope(scopes, "sandboxes:read") && hasScope(scopes, "sandboxes:write"))) continue;
      if ((localPage && !local) || (scope && !hasScope(scopes, scope))) continue;
      let href = "#" + (id === "summary" ? "overview" : id);
      if (local) href = page || ((localPage || id === "summary") ? "/#" + id : "/dashboard/#" + id);
      items.push({id, title, glyph, href});
    }
    return { label, items };
  }).filter(group => group.items.length);
}

const sprite = new URL("./navigation.svg", import.meta.url).href;

export function createNavigation(local) {
  const menu = document.querySelector("#menu-links");
  const toggle = document.querySelector("#menu-toggle");
  const nav = document.querySelector("#nav");
  const ask = document.querySelector("[data-ask-screen]");
  let screen = ask.dataset.askScreen;
  const refreshHelp = bindAskOpenWork(ask, () => screen);
  function close() {
    toggle.setAttribute("aria-expanded", "false");
  }
  toggle.addEventListener("click", () => toggle.setAttribute("aria-expanded", String(toggle.getAttribute("aria-expanded") !== "true")));
  nav.addEventListener("click", event => { if (event.target.closest("a")) close(); });
  document.addEventListener("keydown", event => {
    if (event.key === "Escape" && toggle.getAttribute("aria-expanded") === "true") {
      close();
      toggle.focus();
    }
  });
  return {
    update(scopes) {
      menu.innerHTML = navigationGroups(local, scopes).map(({label, items}) =>
        `<div class="nav-group">${label ? `<div class="nav-label">${label}</div>` : ""}
        ${items.map(({id, title, glyph, href}) => `<a data-page="${id}" href="${href}"><svg aria-hidden="true" viewBox="0 0 24 24"><use href="${sprite}#${glyph}"></use></svg>${title}</a>`).join("")}</div>`
      ).join("") + '<div class="nav-group"><a href="https://different-ai.github.io/differently/docs/guides/console/#browser-assistance" target="_blank" rel="noreferrer">Browser assistance</a></div>';
      nav.hidden = toggle.hidden = false;
    },
    select(id) {
      const current = id === "overview" ? "summary" : id;
      for (const link of menu.querySelectorAll("a")) {
        if (link.dataset.page === current) link.setAttribute("aria-current", "page");
        else link.removeAttribute("aria-current");
      }
      const label = menu.querySelector('[aria-current]')?.textContent;
      if (screen !== label) {
        screen = label;
        refreshHelp();
      }
      return label;
    },
  };
}
