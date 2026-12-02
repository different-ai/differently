"""Checks this example. Run: python3 check.py

Merges each install's Compose files with the real `docker compose config`,
then runs the cross-reference checks the README asks `differently diff` to
make before anything runs. Needs Docker Compose (no daemon) and PyYAML. It
starts no container and is not part of `make verify`.
"""
import json, os, re, subprocess, sys
import yaml

root = sys.argv[1] if len(sys.argv) > 1 else os.path.dirname(os.path.abspath(__file__))
rel = os.path.join(root, "release")
stack = yaml.safe_load(open(os.path.join(rel, "stack.yaml")))
failures = []
OVERRIDES = {"size", "storageGiB", "backupDays", "highAvailability", "deletionProtection", "maintenanceWindow"}

def fail(msg):
    failures.append(msg)
    print("FAIL", msg)

def config(files, env):
    cmd = ["docker", "compose"]
    for f in files:
        cmd += ["-f", f]
    cmd += ["config", "--format", "json"]
    clean = {"PATH": os.environ["PATH"], "HOME": os.environ.get("HOME", "")}
    clean.update(env)
    r = subprocess.run(cmd, capture_output=True, text=True, env=clean, cwd=rel)
    return (json.loads(r.stdout), "") if r.returncode == 0 else (None, r.stderr.strip())

def refs(files):
    required, optional = set(), set()
    for f in files:
        for name, op in re.findall(r"\$\{([A-Z0-9_]+)(:\?|:-)?", open(f).read()):
            (required if op == ":?" else optional).add(name)
    return required, optional - required

def check_stack(name, base):
    doc = yaml.safe_load(open(os.path.join(base, "differently.yaml")))
    c = doc["stacks"]["openwork"]
    target = doc["targets"].get(c["target"])
    if not target:
        return fail(f"{name}: target {c['target']} is not defined")
    profile = c["profile"]
    if profile not in stack["profiles"]:
        return fail(f"{name}: no profile {profile}")
    parts = c.get("parts", [])
    scopes = [stack] + [stack["parts"][p] for p in parts]
    for p in parts:
        for req in stack["parts"][p].get("requires", []):
            if req not in parts:
                fail(f"{name}: part {p} requires {req}")
    names = list(stack["profiles"][profile]["files"])
    for p in parts:
        names += stack["parts"][p]["files"]
    files = [os.path.join(rel, f) for f in names] + [os.path.join(base, f) for f in c.get("files", [])]

    def merged(key):
        out = {}
        for s in scopes:
            out.update(s.get(key, {}))
        return out
    inputs, needs, addresses, values = merged("inputs"), merged("needs"), merged("addresses"), dict(merged("values"))
    schedules, volumes = merged("schedules"), merged("volumes")
    needs = {n: d for n, d in needs.items() if d.get("in", names[0]) in names}

    for i in inputs:
        if i not in c.get("inputs", {}):
            fail(f"{name}: input {i} was not given")
    for i in c.get("inputs", {}):
        if i not in inputs:
            fail(f"{name}: input {i} is not one this release asks for")
    for k, v in c.get("values", {}).items():
        values[k] = v

    # How each need is filled. The profile's default is Differently's rule:
    # a container for evaluation, the target cloud's managed product otherwise.
    filled = {}
    for n, d in needs.items():
        o = c.get("needs", {}).get(n, {})
        if d["type"] == "sandboxes":
            filled[n] = "differently"
        elif "existing" in o:
            if not re.match(r"^(secret|env|file):", o["existing"]):
                fail(f"{name}: needs.{n}.existing must be a reference, not a value")
            filled[n] = "existing"
        else:
            filled[n] = o.get("provider", "container" if profile == "evaluation" else "managed")
        if d["type"] == "mysql" and filled[n] == "container" and profile != "evaluation":
            fail(f"{name}: a database in a container has no backups; it is refused outside the evaluation profile")
        extra = set(o) - OVERRIDES - {"provider", "existing"}
        if extra:
            fail(f"{name}: needs.{n} has unknown keys {sorted(extra)}")
    for n in c.get("needs", {}):
        if n not in needs:
            fail(f"{name}: needs.{n} is not a need of the files in use")

    def kind(v):
        if not isinstance(v, dict):
            return "setting"
        if "need" in v:
            return "connection"
        if "generate" in v or "from" in v:
            return "secret"
        return "setting"
    active = {}
    for k, v in values.items():
        if isinstance(v, dict) and "need" in v:
            if v["need"] not in needs:
                continue  # its need is not part of this install
        if isinstance(v, dict) and "input" in v and v["input"] not in inputs:
            fail(f"{name}: {k} reads input {v['input']}, which is not declared")
        if isinstance(v, dict) and "address" in v and v["address"] not in addresses:
            fail(f"{name}: {k} reads address {v['address']}, which is not declared")
        active[k] = v

    required, optional = refs(files)
    for k in sorted(required - set(active)):
        fail(f"{name}: a service asks for {k} and nothing supplies it")
    for k in sorted(set(active) - required - optional):
        fail(f"{name}: {k} is declared and no service reads it")
    for n, d in needs.items():
        if not any(isinstance(v, dict) and v.get("need") == n for v in active.values()):
            fail(f"{name}: need {n} hands its connection to no variable")

    model, err = config(files, {k: f"@@{k}@@" for k in active})
    if model is None:
        return fail(f"{name}: compose config: {err[:300]}")
    services = model["services"]
    readers = {k: set() for k in active}
    for sn, s in services.items():
        for ek, ev in (s.get("environment") or {}).items():
            for k in active:
                token = f"@@{k}@@"
                if ev and token in ev:
                    readers[k].add(sn)
                    if kind(active[k]) != "setting" and ev != token:
                        fail(f"{name}: secret {k} is wired into the larger setting {sn}.{ek}")
    for n, d in needs.items():
        if "service" not in d:
            continue
        if d["service"] not in services:
            fail(f"{name}: need {n} names service {d['service']}, which is not in the files")
        for sn, s in services.items():
            dep = (s.get("depends_on") or {}).get(d["service"])
            if dep and dep.get("required", True):
                fail(f"{name}: {sn} requires {d['service']}, so it cannot be replaced")
    for an, a in addresses.items():
        if a["service"] not in services:
            fail(f"{name}: address {an} names service {a['service']}, which is not in the files")
    for sn, sc in schedules.items():
        if kind(active.get(sc["bearer"])) != "secret":
            fail(f"{name}: schedule {sn} bearer {sc['bearer']} is not a secret in use")
        if re.match(r"http://([a-z-]+):", sc["post"]).group(1) not in services:
            fail(f"{name}: schedule {sn} posts to a service that is not in the files")
    for v in stack["firstRun"]["show"]:
        if v not in active:
            fail(f"{name}: firstRun shows {v}, which nothing supplies")
    mig = stack["update"]["migration"]["service"]
    if mig not in services or services[mig].get("restart") != "no":
        fail(f"{name}: migration service {mig} is not a one-shot service in the files")
    elif not any((s.get("depends_on") or {}).get(mig, {}).get("condition") == "service_completed_successfully" for s in services.values()):
        fail(f"{name}: no service waits for {mig} to complete")
    if c["version"] != stack["version"]:
        fail(f"{name}: asks for version {c['version']}; this release is {stack['version']}")
    for n in stack["update"]["snapshot"]:
        if n not in needs:
            fail(f"{name}: snapshot names {n}, which is not a need")
    for vn in volumes:
        if vn not in model.get("volumes", {}):
            fail(f"{name}: volume {vn} is not in the files")

    deployed = []
    not_deployed = {d["service"] for n, d in needs.items() if "service" in d and filled[n] != "container"}
    for sn, s in sorted(services.items()):
        if sn in not_deployed:
            continue
        reps = (s.get("deploy") or {}).get("replicas")
        deployed.append(sn + (f" x{reps}" if reps else ""))
    kinds = {k: sum(1 for v in active.values() if kind(v) == k) for k in ("setting", "secret", "connection")}
    print(f"ok   {name}: {target['cloud']}, profile {profile}, parts {parts or 'none'}")
    print(f"     deploys: {', '.join(deployed)}")
    print(f"     needs: {', '.join(f'{n}={filled[n]}' for n in sorted(needs))}")
    print(f"     values: {kinds['setting']} settings, {kinds['secret']} secrets, {kinds['connection']} connections; {len(optional - set(active))} variables left at the file's default")
    for k in sorted(active):
        if kind(active[k]) != "setting" and len(readers[k]) > 1:
            print(f"     a change to {k} restarts: {', '.join(sorted(readers[k]))}")
    never = sorted(k for k, v in active.items() if isinstance(v, dict) and v.get("rotate") == "never")
    print(f"     never regenerated: {', '.join(never)}")
    return model

# Laptop: plain Compose with the example env file, and refused without one.
env = dict(l.strip().split("=", 1) for l in open(os.path.join(root, "install/laptop/env.example")) if l.strip() and not l.startswith("#"))
model, err = config(["compose.yaml"], env)
print("ok   laptop: plain docker compose loads with the example env:", ", ".join(sorted(model["services"]))) if model else fail("laptop: " + err[:200])
model, err = config(["compose.yaml"], {})
print("ok   laptop with no .env is refused:", err.splitlines()[-1][:100]) if model is None and "OPENWORK_" in err else fail("laptop: loads with no variables")
all_files = sorted(f for f in os.listdir(rel) if f.startswith("compose"))
for f in all_files:
    if "ifferently" in open(os.path.join(rel, f)).read().replace("HEADLESS_DIFFERENTLY_", "").replace("DIFFERENTLY_", ""):
        fail(f"{f} mentions Differently")
used = set(sum((p["files"] for p in stack["profiles"].values()), []) + sum((p["files"] for p in stack["parts"].values()), []))
if used != set(all_files):
    fail(f"files no profile or part uses: {sorted(set(all_files) - used)}; missing: {sorted(used - set(all_files))}")

for inst in ["accept", "adjust", "replace"]:
    m = check_stack(inst, os.path.join(root, "install", inst))
    if inst == "replace" and m:
        den, web = m["services"]["den"]["deploy"], m["services"]["web"]["deploy"]
        if den["replicas"] != 2 or den["resources"]["limits"]["memory"] != str(4 * 1024**3) or web["replicas"] != 3:
            fail(f"replace: the override did not apply: {den} {web}")

print("FAILED" if failures else "all checks passed")
sys.exit(1 if failures else 0)
