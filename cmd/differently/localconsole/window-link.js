// The console window and `differently console show`. Every page of the
// console keeps one event stream open to the CLI that serves it. A show moves
// the window to a screen, outlines the first thing on it whose words match,
// and answers with where the window is, so the agent that asked knows the
// person sees it without opening the console anywhere itself.
import { drawsHere, visit } from "/routes.js";

const PENDING = "differently.show";
let link = "";

function post(path, body) {
  return fetch(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) }).catch(() => {});
}

function focused() {
  if (link) post("/local/window/focus", { link });
}

// The words of an element, on one line.
const words = (el) => (el.textContent || "").replace(/\s+/g, " ").trim();

// Something the person can see, or will see once its <details> opens.
function showable(el) {
  if (el.closest("[hidden], script, style, template, noscript")) return false;
  return el.getClientRects().length > 0 || Boolean(el.closest("details:not([open])"));
}

// find is the element the words name: its id or form name first, then the
// element with the fewest words that holds them, preferring one whose words
// are exactly them. Labels, headings and buttons come before other text.
const NAMED = "label, legend, summary, h1, h2, h3, h4, th, dt, button, a, [role=tab], option";

export function find(root, wanted) {
  const want = wanted.replace(/\s+/g, " ").trim().toLowerCase();
  if (!want) return null;
  const byName = root.querySelector(`[id="${CSS.escape(wanted)}"], [name="${CSS.escape(wanted)}"]`);
  if (byName && showable(byName)) return byName;
  let best = null, bestScore = Infinity;
  for (let el of root.querySelectorAll("*")) {
    const text = words(el).toLowerCase();
    if (!text.includes(want) || !showable(el)) continue;
    // A parent of a match is never better than the match.
    if ([...el.children].some((c) => words(c).toLowerCase().includes(want))) continue;
    // Words inside a label or a button name that label or button.
    const named = el.closest(NAMED);
    if (named && named !== el && words(named).length <= text.length + 40) el = named;
    const all = words(el).toLowerCase();
    const score = (all === want ? 0 : 1000) + (el.matches(NAMED) ? 0 : 500) + all.length;
    if (score < bestScore) { best = el; bestScore = score; }
  }
  return best;
}

const STYLE = `
.dly-shown { outline: 3px solid var(--accent, #007557); outline-offset: 3px; border-radius: 6px;
  box-shadow: 0 0 0 8px color-mix(in srgb, var(--accent, #007557) 22%, transparent); animation: dly-shown 1s ease-in-out 3; }
@keyframes dly-shown { 50% { box-shadow: 0 0 0 2px color-mix(in srgb, var(--accent, #007557) 10%, transparent); } }
@media (prefers-reduced-motion: reduce) { .dly-shown { animation: none; } }`;

function highlight(el) {
  if (!document.getElementById("dly-shown-style")) {
    const style = document.createElement("style");
    style.id = "dly-shown-style";
    style.textContent = STYLE;
    document.head.append(style);
  }
  for (let d = el.closest("details:not([open])"); d; d = d.parentElement?.closest("details:not([open])")) d.open = true;
  const target = el.matches("option") ? el.closest("select") || el : el;
  target.scrollIntoView({ block: "center", behavior: matchMedia("(prefers-reduced-motion: reduce)").matches ? "auto" : "smooth" });
  target.classList.remove("dly-shown");
  void target.offsetWidth;
  target.classList.add("dly-shown");
  setTimeout(() => target.classList.remove("dly-shown"), 6000);
  const control = target.matches("label") ? target.control : target.matches("input, select, textarea") ? target : null;
  control?.focus({ preventScroll: true });
  return target;
}

// A screen draws after it has read what it shows, so what to highlight is
// looked for again for a few seconds.
async function point(show) {
  const answer = { id: show.id };
  if (show.highlight) {
    let el = null;
    for (const until = Date.now() + 6000; !el && Date.now() < until; ) {
      el = find(document.body, show.highlight);
      if (!el) await new Promise((r) => setTimeout(r, 200));
    }
    answer.found = Boolean(el);
    if (el) answer.label = (highlight(el).innerText || "").replace(/\s+/g, " ").trim().slice(0, 120);
  } else {
    // Let a screen drawn in place set its title.
    await new Promise((r) => setTimeout(r, 300));
  }
  answer.title = document.title;
  answer.path = location.pathname + location.search;
  await post("/local/window/shown", answer);
}

function show(event) {
  const url = new URL(event.path, location.origin);
  if (url.origin !== location.origin) return;
  // One thing is highlighted at a time.
  for (const el of document.querySelectorAll(".dly-shown")) el.classList.remove("dly-shown");
  const here = url.pathname + url.search === location.pathname + location.search;
  if (here || drawsHere(url.href)) {
    if (!here) visit(url.pathname + url.search);
    // Give the screen a moment to start drawing before looking.
    setTimeout(() => point(event), here ? 0 : 50);
    return;
  }
  // Another document: the show waits in this tab for the page that loads.
  sessionStorage.setItem(PENDING, JSON.stringify(event));
  visit(url.pathname + url.search);
}

export function connectWindow() {
  if (!window.EventSource) return;
  const pending = sessionStorage.getItem(PENDING);
  if (pending) {
    sessionStorage.removeItem(PENDING);
    try { point(JSON.parse(pending)); } catch { /* not a show */ }
  }
  const events = new EventSource("/local/window/events");
  events.addEventListener("hello", (e) => {
    link = JSON.parse(e.data).link;
    if (document.hasFocus()) focused();
  });
  events.addEventListener("show", (e) => show(JSON.parse(e.data)));
  addEventListener("focus", focused);
}
