// Use the runtime recorded on each sandbox. Pool names and CLI sign-ins do
// not identify the cloud hosting an OpenSandbox deployment.
export function providerName(adapter) {
  const names = {daytona:"Daytona", freestyle:"Freestyle", opensandbox:"OpenSandbox",
    devhost:"Local runtime", fake:"Test runtime", aws:"AWS", azure:"Microsoft Azure", gcp:"Google Cloud"};
  return Object.hasOwn(names, adapter) ? names[adapter] : adapter || "Provider unreported";
}

export function placementProvider(sb, pool) {
  const cloud = {azure:"Microsoft Azure", gcp:"Google Cloud", aws:"AWS"};
  if (sb.adapter === "opensandbox" && pool?.adapter === sb.adapter && Object.hasOwn(cloud, pool.cloud)) {
    return cloud[pool.cloud] + " (OpenSandbox)";
  }
  return providerName(sb.adapter);
}

export async function runningByProject(read, projectId, pools = []) {
  const query = new URLSearchParams({status:"running", limit:"500"});
  if (projectId) query.set("projectId", projectId);
  const poolByName = new Map(pools.map(p => [p.pool, p]));
  const result = new Map();
  const seen = new Set();
  const cursors = new Set();
  for (;;) {
    const {items, nextCursor} = await read("/v1/sandboxes?" + query);
    for (const sb of items) {
      if (!sb.id || !sb.projectId || sb.status !== "running" || seen.has(sb.id) || (projectId && sb.projectId !== projectId)) continue;
      seen.add(sb.id);
      if (!result.has(sb.projectId)) result.set(sb.projectId, {count:0, providers:new Set()});
      const activity = result.get(sb.projectId);
      activity.count++;
      activity.providers.add(placementProvider(sb, poolByName.get(sb.pool)));
    }
    if (!nextCursor) return result;
    if (cursors.has(nextCursor)) throw new Error("Could not finish reading sandbox activity.");
    cursors.add(nextCursor);
    query.set("cursor", nextCursor);
  }
}

export function activityLabel(activity, available) {
  if (!available) return "Sandbox activity unavailable";
  if (!activity) return "No running sandboxes";
  const count = activity.count === 1 ? "1 running sandbox" : activity.count + " running sandboxes";
  return count + " · " + [...activity.providers].sort().join(", ");
}

// A console whose projects hold nothing yet, no saved plan and no running
// sandbox, is still a first visit: the home page says what Differently does.
// Activity that could not be read says nothing either way.
export function nothingYet({ projects, activity, plans }) {
  if (!projects.length) return true;
  return Boolean(activity) && !plans.length && !projects.some(p => activity.get(p.id));
}

// The stacks named by setup files no project owns, counted.
export const looseStacks = ({ setupFiles = [] }) => setupFiles.reduce((n, f) => n + (f.stacks?.length || 0), 0);

// What Summary's Projects section opens on. While no project holds anything
// (nothingYet), setup files on this machine that name applications come
// first and a new project is offered after them; the invitation to create a
// first project is kept for a machine with nothing at all. Otherwise the
// projects lead.
export function summaryLead(read) {
  if (!nothingYet(read)) return "projects";
  return looseStacks(read) > 0 ? "applications" : "first";
}

// changing says a stack's state is moving: a deployment in progress, or
// replicas still becoming ready. A page that shows it reads it again sooner.
export const changing = s => s?.deployment === "in-progress" || (s?.deployment === "deployed" && s.workloads && s.ready < s.desired);
