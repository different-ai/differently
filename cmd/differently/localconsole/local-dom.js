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
