export function monthlyEstimate(components) {
  const quotes = components.flatMap(component => component.estimate ? [component.estimate] : []);
  const detail = quotes.length + " of " + components.length + " components priced";
  if (!quotes.length) return {value:"Unpriced", detail};
  if (quotes.length !== components.length) return {value:"Incomplete", detail};
  if (new Set(quotes.map(quote => quote.currency)).size !== 1) return {value:"Mixed currencies", detail};
  const cents = quotes.reduce((total, quote) => total + Math.round(Number(quote.monthly) * 100), 0);
  const value = quotes[0].currency + " " + (cents / 100).toLocaleString(undefined, {minimumFractionDigits:2, maximumFractionDigits:2});
  return {value, detail};
}

// dnsStatus is a DNS entry's state as differently status says it: the
// state's label, and the CLI's own sentence for it.
export function dnsStatus(observation) {
  const status = (label, detail, tone = "") => ({label, detail, tone});
  if (!observation) return status("Checking…", "Reading the entry's records from its DNS provider, as differently cloud dns diff does.");
  const text = observation.text ? observation.text[0].toUpperCase() + observation.text.slice(1) + "." : "";
  switch (observation.state) {
    case "matches": return status("Records match", text, "good");
    case "differs": return status("Records differ", text, "warn");
    case "waiting": return status("Waiting", text);
  }
  return status("Unknown", text || "The entry's records could not be read.");
}

// dnsRecordLine is one record as cloud dns diff prints it.
export function dnsRecordLine(record) {
  const after = record.after + (record.aliasZone ? " in hosted zone " + record.aliasZone : "");
  return record.action + " " + record.host + " " + record.type + ": " + (record.before || "(absent)") + " → " + after;
}

export function componentStatus(component, observation) {
  const status = (label, detail, tone = "") => ({label, detail, tone});
  if (component.dnsEntry) return dnsStatus(observation);
  if (component.clusterTarget) {
    if (!observation) return status("Checking…", "Checking the Kubernetes API for this target.");
    return observation.reachable
      ? status("API ready", "The Kubernetes API for the configured target passed its readiness check.", "good")
      : status("Unverified", "This cluster is in the plan. Its Kubernetes API readiness could not be confirmed.");
  }
  if (component.external) return status("External connection", "This setup references an existing service. Its health is unverified.");
  if (component.dependency) return status("Configured", "The release requests this dependency. Its health is unverified.");
  if (!component.release) return status("In plan", "Listed in the setup file. Live deployment has not been verified.");

  const state = observation?.state;
  const workload = observation?.workloads?.find(item => item.name.toLowerCase() === component.workload?.toLowerCase());
  if (state === "failed") return status("Release failed", "Helm reports a failed release.", "bad");
  if (state && !["deployed", "Unknown", "No Helm release found"].includes(state)) return status(state, "Reported by Helm for " + component.release, "warn");
  if (workload) {
    const replicas = workload.ready + " of " + workload.desired + " replicas ready";
    if (workload.desired === 0) return status("Scaled to zero", replicas);
    if (workload.ready === workload.desired) return status("Ready", replicas, "good");
    return status(workload.ready + " of " + workload.desired + " ready", replicas, "warn");
  }
  if (state === "No Helm release found") return status("Planned", "No matching Helm release was found in this namespace.");
  if (state === "deployed") return status("Release deployed", "Helm reports this release deployed. Component readiness is unverified.", "good");
  if (component.source === "deployment") return status("Installed in session", "The installer recorded completion. Current health is unverified.");
  if (observation) return status("Unverified", "This component is in the plan. The cluster did not return a release status.");
  return component.context ? status("Checking…", "Reading cluster status.") : status("In plan", "No cluster context is configured.");
}

export function deploymentStatus(checks) {
  const releases = Array.from(checks);
  const known = releases.filter(check => check.state && check.state !== "Unknown");
  const detail = known.length + " of " + releases.length + (releases.length === 1 ? " Helm release checked" : " Helm releases checked");
  if (!releases.length) return {value:"No releases", detail:"See individual components"};
  if (releases.some(check => check.attention || check.state === "failed")) return {value:"Needs attention", detail};
  if (!known.length) return {value:"Unverified", detail};
  if (known.some(check => check.state.startsWith("pending-") || check.state === "uninstalling")) return {value:"In progress", detail};
  const deployed = known.filter(check => check.state === "deployed").length;
  if (deployed) return {value:deployed + " deployed", detail};
  if (known.length === releases.length && known.every(check => check.state === "No Helm release found")) return {value:"Planned", detail};
  return {value:"0 deployed", detail};
}
