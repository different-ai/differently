import { bindAskOpenWork } from "./ask-openwork.js";

// Both embedded pages use the same destinations when served by the CLI. An
// entry with a path is a page of the local console, at that address.
const groups = [
  ["", [["summary", "Summary", "home", "", "/"], ["projects", "Projects", "folder", "", "/projects"]]],
  // Where things run, then what runs. A pool is listed as sandbox capacity and
  // a stack as an application: the menu uses the plain word, the page explains
  // the product's.
  ["Infrastructure", [["install", "Set up providers", "plus", "", "/providers/setup"], ["pools", "Sandbox capacity", "server", "admin"], ["cloud", "Cloud resources", "cloud", "", "/cloud"], ["machine", "This machine", "monitor", "", "/machine"]]],
  ["Resources", [["sandboxes", "Sandboxes", "box", "sandboxes:read"], ["stacks", "Applications", "box", "", "/stacks"], ["workspaces", "Workspaces", "box", "sandboxes:read"], ["storage", "Storage", "server", "storage:read"]]],
  ["Monitoring", [["activity", "Live activity", "pulse", "sandboxes:read"], ["usage", "Usage", "chart", "usage:read"], ["audit", "Audit log", "list", "audit:read"]]],
  ["Settings", [["installation", "Installation", "list", "", "/settings/installation"], ["setup-file", "Setup file", "settings", "", "/settings/setup-file"], ["cloud-secrets", "Cloud secrets", "lock", "", "/cloud/secrets"], ["keys", "API keys", "key", "keys:write"], ["organizations", "Organizations", "users", "admin"], ["trust", "Trust report", "shield", "admin"]]],
  ["Help", [["demos", "Try a sandbox", "play", "", "/demos"]]],
];

export function hasScope(scopes, scope) {
  return scopes.includes("admin") || scopes.includes(scope) || (scope !== "admin" && scopes.includes("org:admin"));
}

export function navigationGroups(local, scopes) {
  return groups.map(([label, entries]) => {
    const items = [];
    for (const [id, title, glyph, scope, page] of entries) {
      const localPage = !scope && id !== "summary";
      if (!local && id === "projects" && hasScope(scopes, "sandboxes:read")) {
        items.push({id:"sandboxes", title:"Sandboxes", glyph:"box", href:"#sandboxes"});
      }
      if (!local && id === "sandboxes") continue;
      if ((localPage && !local) || (scope && !hasScope(scopes, scope))) continue;
      let href = "#" + (id === "summary" ? "overview" : id);
      if (local) href = page || "/dashboard/#" + id;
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
  let lastMenu;
  let selected;
  const icons = {Infrastructure: "server", Resources: "box", Monitoring: "pulse", Settings: "settings", Help: "help"};
  const icon = glyph => `<svg aria-hidden="true" viewBox="0 0 24 24"><use href="${sprite}#${glyph}"></use></svg>`;
  return {
    update(scopes) {
      const groups = navigationGroups(local, scopes);
      if (!groups.some(group => group.label === "Help")) groups.push({label: "Help", items: []});
      const html = groups.map(({label, items}) => {
        let links = items.map(({id, title, glyph, href}) =>
          `<a data-page="${id}" href="${href}">${icon(glyph)}${title}</a>`).join("");
        if (!label) return `<div class="nav-primary">${links}</div>`;
        if (label === "Help") {
          if (local) links += '<a href="/tour">Replay tour</a>';
          links += '<a href="https://different-ai.github.io/differently/docs/guides/console/#browser-assistance" target="_blank" rel="noreferrer">Browser assistance</a>';
        }
        return `<details class="nav-group" name="console-navigation" data-group="${label}"><summary>${icon(icons[label])}${label}</summary><div>${links}</div></details>`;
      }).join("");
      if (html === lastMenu) return;
      const openGroup = menu.querySelector("details[open]")?.dataset.group;
      lastMenu = html;
      menu.innerHTML = html;
      for (const group of menu.querySelectorAll("details")) group.open = group.dataset.group === openGroup;
      selected = undefined;
      nav.hidden = toggle.hidden = false;
    },
    select(id) {
      // Creating a sandbox and setting up a project are done from a project.
      const current = id === "overview" ? "summary" : (id === "launch" || id === "setup") && local ? "projects" : id;
      for (const link of menu.querySelectorAll("a")) {
        if (current && link.dataset.page === current) link.setAttribute("aria-current", "page");
        else link.removeAttribute("aria-current");
      }
      const active = menu.querySelector('[aria-current]');
      if (selected !== current) {
        const group = active?.closest("details");
        if (group) group.open = true;
        selected = current;
      }
      const label = local && id === "launch" ? "Create sandbox" : local && id === "setup" ? "Project setup" : local && current === "start" ? "Start here" : active?.textContent;
      if (screen !== label) {
        screen = label;
        refreshHelp();
      }
      return label;
    },
  };
}
