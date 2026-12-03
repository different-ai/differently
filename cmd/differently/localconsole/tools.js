// The programs Differently runs and does not ship: tofu or terraform, and
// helm. This shows what is installed and, for what is not, the official
// install command, with a button that runs it. The page sends the program
// and the method's ID; the server looks the command up again and runs only
// its own. A command that asks for a password is shown to copy.
//
// renderToolPrerequisites(element, { only, quiet, onChange })
//   only      programs to show: ["helm"], default all three
//   quiet     show nothing when everything shown is installed
//   onChange  called after an install finishes
(function () {
  let timer;

  async function call(path, data) {
    const response = await fetch(
      "/local/tools" + path,
      data === undefined
        ? {}
        : {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(data),
          },
    );
    if (!response.ok) {
      const error = await response.json().catch(() => ({}));
      throw new Error(error.message || "Request failed (" + response.status + ")");
    }
    return response.json();
  }

  function node(tag, text, className) {
    const element = document.createElement(tag);
    if (text !== undefined) element.textContent = text;
    if (className) element.className = className;
    return element;
  }

  function headline(tool, page) {
    if (tool.ok) {
      let text = tool.product + " " + tool.version + " at " + tool.path;
      if (tool.program === page.inUse) text += ". Differently runs this one.";
      return text;
    }
    if (tool.found) return tool.problem + " (" + tool.path + ")";
    return tool.product + " is not installed.";
  }

  function renderJob(status, job) {
    status.replaceChildren();
    if (!job || !job.status) return;
    const steps = node("ol");
    for (const step of (job.steps || []).slice(-12)) steps.append(node("li", step));
    status.append(steps);
    if (job.error) status.append(node("p", job.error, "fix-error"));
  }

  async function render(element, options) {
    options = options || {};
    clearTimeout(timer);
    let page;
    try {
      page = await call("");
    } catch (error) {
      element.replaceChildren(node("p", error.message, "fix-error"));
      return;
    }
    const shown = page.tools.filter(
      (tool) => !options.only || options.only.includes(tool.program),
    );
    const terraform = shown.filter((tool) => tool.program !== "helm");
    const terraformReady = terraform.some((tool) => tool.ok);
    // One Terraform tool is enough: do not offer the other once one is good.
    const missing = shown.filter(
      (tool) => !tool.ok && (tool.program === "helm" || !terraformReady || tool.found),
    );
    const running = page.job.status === "running";
    element.replaceChildren();
    if (options.quiet && !missing.length && !running && page.job.status !== "failed") return;

    const box = node("div", undefined, "fixes");
    for (const tool of shown) {
      if (!tool.ok && !missing.includes(tool)) continue;
      const item = node("section", undefined, "fix");
      item.append(node("strong", tool.program), node("p", headline(tool, page)));
      if (tool.ok) {
        const both = terraform.filter((other) => other.ok).length > 1;
        if (both && tool.program !== "helm" && tool.program !== page.inUse) {
          const use = node("button", "Use " + tool.program + " instead");
          use.type = "button";
          use.addEventListener("click", async () => {
            try {
              await call("/use", { program: tool.program });
            } catch (error) {
              item.append(node("p", error.message, "fix-error"));
              return;
            }
            render(element, options);
          });
          item.append(
            node(
              "p",
              "A target whose state the other tool wrote keeps needing that tool: the two do not share a state format.",
            ),
            use,
          );
        }
        box.append(item);
        continue;
      }
      for (const method of tool.methods) {
        const way = node("div");
        if (!method.lines?.length) {
          const link = node("a", "Install " + tool.product + ": " + method.docs);
          link.href = method.docs;
          link.target = "_blank";
          link.rel = "noreferrer";
          way.append(link);
          if (method.note) way.append(node("p", method.note));
          item.append(way);
          continue;
        }
        const details = node("details");
        details.open = method === tool.methods[0];
        details.append(node("summary", method.label), node("pre", method.lines.join("\n")));
        if (method.note) details.append(node("p", method.note));
        const source = node("a", "From " + method.docs);
        source.href = method.docs;
        source.target = "_blank";
        source.rel = "noreferrer";
        details.append(source);
        if (method.sudo) {
          details.append(
            node(
              "p",
              "This asks for your password, so run it in a terminal, or run: differently tools install " +
                tool.program,
            ),
          );
        } else {
          const run = node("button", "Run this for me");
          run.type = "button";
          run.disabled = running;
          run.addEventListener("click", async () => {
            for (const button of element.querySelectorAll(".fix button")) button.disabled = true;
            try {
              await call("/install", { program: tool.program, method: method.id });
            } catch (error) {
              details.append(node("p", error.message, "fix-error"));
              for (const button of element.querySelectorAll(".fix button")) button.disabled = false;
              return;
            }
            poll(element, options);
          });
          details.append(node("p"), run);
        }
        way.append(details);
        item.append(way);
      }
      box.append(item);
    }
    const status = node("div", undefined, "fix-status");
    status.setAttribute("role", "status");
    // A finished install is shown while what it installed is still there.
    const installed = page.tools.find((tool) => tool.program === page.job.planId);
    if (page.job.status !== "ready" || installed?.ok) renderJob(status, page.job);
    box.append(status);
    element.append(box);
    if (running) timer = setTimeout(() => poll(element, options), 2000);
  }

  async function poll(element, options) {
    clearTimeout(timer);
    let job;
    try {
      job = await call("/job");
    } catch (error) {
      return;
    }
    if (job.status === "running") {
      const status = element.querySelector(".fix-status");
      if (status) renderJob(status, job);
      timer = setTimeout(() => poll(element, options), 2000);
      return;
    }
    await render(element, options);
    if (job.status === "ready" && options.onChange) options.onChange();
  }

  window.renderToolPrerequisites = render;
})();
