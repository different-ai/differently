// A loopback cookie remembers the choice even when the CLI picks a new port.
// It contains only the dismissal flag and never enters the installation file.
const dismissed = "dly_console_tour=done";

export function mountStartTour(start) {
  const tour = start.querySelector("#start-tour");
  const home = start.querySelector("#start-home");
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
    next.textContent = index === steps.length - 1 ? "Get started" : "Next";
    if (focus) steps[index].querySelector("h1").focus();
  }

  function open(focus) {
    home.hidden = true;
    tour.hidden = false;
    showStep(0, focus);
  }

  function finish() {
    tour.hidden = true;
    home.hidden = false;
    home.querySelector("h1").focus();
    try { document.cookie = dismissed + "; Path=/; Max-Age=31536000; SameSite=Strict"; } catch {}
  }

  tour.querySelector("#tour-skip").addEventListener("click", finish);
  back.addEventListener("click", () => showStep(index - 1));
  next.addEventListener("click", () => {
    if (index === steps.length - 1) finish();
    else showStep(index + 1);
  });
  start.querySelector("#tour-replay").addEventListener("click", () => open(true));
  tour.addEventListener("keydown", event => {
    if (event.key === "Escape") finish();
  });

  let seen = false;
  try { seen = document.cookie.split(";").some(cookie => cookie.trim() === dismissed); } catch {}
  if (!seen) open(false);
}
