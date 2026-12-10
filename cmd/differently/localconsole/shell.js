// The install wizard and the demo gallery are pages of their own, but they sit
// in the same frame as the local console: its navigation rail, marking the page
// named by <body data-page>.
import { createNavigation } from "/dashboard/navigation.js";

import { registerScreenTools } from "/dashboard/webmcp.js";
import { connectWindow } from "/window-link.js";

registerScreenTools(document, "Local console");
connectWindow();
const navigation = createNavigation(true);
const page = document.body.dataset.page;
navigation.update([]);
navigation.select(page);
fetch("/v1/me")
  .then((res) => (res.ok ? res.json() : null))
  .then((me) => {
    if (!me) return;
    navigation.update(me.scopes || []);
    navigation.select(page);
  })
  .catch(() => {});
