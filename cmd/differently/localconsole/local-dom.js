export function el(tag, text, cls) {
  const node = document.createElement(tag);
  if (text) node.textContent = text;
  if (cls) node.className = cls;
  return node;
}
export async function json(path, options) {
  const response = await fetch(path, options);
  if (!response.ok) throw new Error("Could not read this information.");
  return response.json();
}

export function glyph(name) {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("class", "console-glyph");
  const use = document.createElementNS(ns, "use");
  use.setAttribute("href", "/dashboard/navigation.svg#" + name);
  svg.append(use);
  return svg;
}
