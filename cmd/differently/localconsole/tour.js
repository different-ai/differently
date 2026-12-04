// A loopback cookie remembers the choice even when the CLI picks a new port.
// It contains only the dismissal flag and never enters the installation file.
import { paths, visit } from "./routes.js";

const dismissed = "dly_console_tour=done";

export function tourDismissed() {
  try { return document.cookie.split(";").some(cookie => cookie.trim() === dismissed); } catch { return false; }
}

export function mountStartTour(start, onStep) {
  const tour = start.querySelector("#start-tour");
  const steps = [...tour.querySelectorAll("[data-tour-step]")];
  const position = tour.querySelector("#tour-position");
  const progress = tour.querySelector("#tour-progress");
  const back = tour.querySelector("#tour-back");
  const next = tour.querySelector("#tour-next");
  let index = 0;

  function showStep(number, focus = true) {
    index = number;
    for (const [i, step] of steps.entries()) step.hidden = i !== index;
    position.textContent = `Step ${index + 1} of ${steps.length}`;
    progress.max = steps.length;
    progress.value = index + 1;
    back.hidden = index === 0;
    next.textContent = index === steps.length - 1 ? "Open console" : "Next";
    onStep();
    if (focus) steps[index].querySelector("h1").focus();
  }

  function finish() {
    try { document.cookie = dismissed + "; Path=/; Max-Age=31536000; SameSite=Strict"; } catch {}
    visit(paths.summary, { replace: true });
  }

  tour.querySelector("#tour-skip").addEventListener("click", finish);
  back.addEventListener("click", () => showStep(index - 1));
  next.addEventListener("click", () => {
    if (index === steps.length - 1) finish();
    else showStep(index + 1);
  });
  tour.addEventListener("keydown", event => {
    if (event.key === "Escape") finish();
  });

  return () => showStep(0);
}
