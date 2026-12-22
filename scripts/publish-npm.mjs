// Publishes the TypeScript SDK's tarball to npm, for release.yml's `npm` job.
//
//   node scripts/publish-npm.mjs differently-sdk-0.1.0-rc.13.tgz
//
// A version with a prerelease part (0.1.0-rc.13) goes out under the dist-tag
// `next`, any other under `latest`, so a candidate never becomes what a plain
// `npm install @differently/sdk` installs once a stable release exists.
//
// Running it again is safe: a version npm already has is left as it is. npm
// signs in by itself, from the workflow's OIDC identity (trusted publishing).
// NPM_CONFIG_REGISTRY points it at another registry; the test does that.
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";

const tarball = process.argv[2];
if (!tarball) {
  console.error("usage: node scripts/publish-npm.mjs TARBALL");
  process.exit(2);
}
const registry = (process.env.NPM_CONFIG_REGISTRY ?? "https://registry.npmjs.org").replace(/\/+$/, "");

const packed = spawnSync("tar", ["-xzOf", tarball, "package/package.json"], { encoding: "utf8" });
if (packed.status !== 0) throw new Error(`cannot read ${tarball}: ${packed.stderr}`);
const { name, version } = JSON.parse(packed.stdout);
const tag = version.includes("-") ? "next" : "latest";
const integrity = `sha512-${createHash("sha512").update(readFileSync(tarball)).digest("base64")}`;

// The integrity npm has for this version, or undefined when it has none.
// Anything but a clear yes or no is an error: guessing "no" would publish.
async function published() {
  const url = `${registry}/${name.replace("/", "%2f")}/${version}`;
  const res = await fetch(url, { headers: { "cache-control": "no-cache" } });
  if (res.status === 404) return undefined;
  if (!res.ok) throw new Error(`${url} answered ${res.status}`);
  return (await res.json()).dist?.integrity ?? "unknown";
}

function already(found) {
  if (found === integrity) {
    console.log(`${name}@${version} is on npm already, with these contents. Nothing to do.`);
  } else {
    // npm never replaces a version, so this is for a person to look at.
    console.log(`::warning::${name}@${version} is on npm already, with other contents (${found}, here ${integrity}). It was left as it is.`);
  }
}

const before = await published();
if (before) {
  already(before);
} else {
  console.log(`publishing ${name}@${version} under the dist-tag ${tag}`);
  const run = spawnSync("npm", ["publish", resolve(tarball), "--access", "public", "--tag", tag], { stdio: "inherit" });
  if (run.status !== 0) {
    // Another run may have published it since the question above.
    const after = await published();
    if (!after) process.exit(1);
    already(after);
  }
}
