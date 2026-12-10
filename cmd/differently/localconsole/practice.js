// Practice mode's banner: its options, and the room the fixed bar needs. The
// server adds the banner and this script to every page only in practice mode.
const banner = document.getElementById("practice-banner");
const controls = document.getElementById("practice-controls");

const el = (tag, text, cls) => {
  const node = document.createElement(tag);
  if (text) node.textContent = text;
  if (cls) node.className = cls;
  return node;
};
async function call(path, body) {
  const res = await fetch(path, body === undefined ? {} : { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  const out = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(out.problem || "Practice mode could not do that. Try again.");
  return out;
}

// Pages under the bar: the bar's height can change when its words wrap.
const fit = () => document.documentElement.style.setProperty("--practice-height", banner.offsetHeight + "px");
new ResizeObserver(fit).observe(banner);
fit();

const details = el("details");
const panel = el("div", "", "practice-panel");
const said = el("p");
said.setAttribute("role", "status");
details.append(el("summary", "Practice options"), panel);
controls.append(details);

const clouds = { gcp: "Google Cloud", azure: "Microsoft Azure", aws: "AWS" };
function draw(state) {
  const boxes = {};
  const option = (key, label) => {
    const row = el("label");
    const box = el("input");
    box.type = "checkbox"; box.checked = state.scenario[key];
    box.onchange = async () => {
      try {
        draw(await call("/local/practice/scenario", Object.fromEntries(Object.entries(boxes).map(([k, b]) => [k, b.checked]))));
        said.textContent = "Saved. It applies from the next check or deployment.";
      } catch (e) { said.textContent = e.message; }
    };
    boxes[key] = box;
    row.append(box, el("span", label));
    return row;
  };
  const act = (label, run, done) => {
    const b = el("button", label);
    b.type = "button";
    b.onclick = async () => {
      b.disabled = true;
      try { const next = await run(); if (next) draw(next); said.textContent = done; }
      catch (e) { said.textContent = e.message; b.disabled = false; }
    };
    return b;
  };
  const signedIn = Object.keys(clouds).filter(c => state.signedIn[c] && !state.expired[c]).map(c => clouds[c]);
  const signIns = el("div", "", "practice-actions");
  signIns.append(
    act("Expire cloud sign-ins", () => call("/local/practice/sign-in", { expire: true }), "Sign-ins expired. Check a connection to see it."),
    act("Sign in to AWS", () => call("/local/practice/sign-in", { cloud: "aws" }), "AWS is signed in, as after aws sso login in a terminal."));
  const reset = el("div", "", "practice-actions");
  reset.append(act("Start over", async () => {
    if (!confirm("Remove the plans saved in practice and put the simulated clouds and clusters back to the start? Projects on the practice server stay.")) return;
    await call("/local/practice/reset", {});
    location.assign("/");
  }, ""));
  panel.replaceChildren(
    el("h2", "Try what can go wrong"),
    option("noCLI", "The cloud CLIs gcloud, az and aws are not installed"),
    option("failDeploy", "Deployments fail"),
    option("neverReady", "Replicas never become ready"),
    el("h2", "Cloud sign-ins"),
    el("p", signedIn.length ? "Signed in: " + signedIn.join(", ") + "." : "No cloud is signed in. Sign in from Connections, as in a normal run."),
    signIns,
    el("h2", "Practice folder"),
    el("p", "Plans saved here are kept apart from a normal run, in:"), el("code", state.home),
    el("p", "Start over removes them and what was deployed in the simulation, a failed deployment included."),
    reset, said);
}
call("/local/practice").then(draw).catch(e => { panel.replaceChildren(el("p", e.message)); });
document.addEventListener("keydown", event => { if (event.key === "Escape" && details.open) { details.open = false; details.querySelector("summary").focus(); } });
