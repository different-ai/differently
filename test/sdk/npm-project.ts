// What test/sdk/check.sh runs in the project it installed the npm package
// into: a sandbox against the local dev server, with no key and no project.
import { Differently, DifferentlyError, SDK_VERSION } from "@differently/sdk";

declare const process: { env: Record<string, string | undefined>; version: string };

function expect(what: string, got: unknown, want: unknown): void {
  if (got !== want) throw new Error(`${what}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
}

expect("SDK_VERSION", SDK_VERSION, process.env.EXPECT_VERSION);
const differently = new Differently();
const sandbox = await differently.sandboxes.create();
try {
  const result = await sandbox.exec("echo hello from npm");
  expect("exit code", result.exitCode, 0);
  expect("stdout", result.stdout.trim(), "hello from npm");
  await sandbox.files.write("note.txt", "hi");
  expect("the file", await sandbox.files.readText("note.txt"), "hi");
  let streamed = "";
  for await (const ev of sandbox.execStream("echo streamed")) {
    if (ev.type === "stdout") streamed += ev.data;
  }
  expect("the stream", streamed.trim(), "streamed");
} finally {
  await sandbox.delete();
}
try {
  await differently.sandboxes.get("sbx_missing");
  throw new Error("a missing sandbox was found");
} catch (err) {
  if (!(err instanceof DifferentlyError)) throw err;
  expect("error code", err.code, "not_found");
}
console.log(`@differently/sdk ${SDK_VERSION} on Node.js ${process.version}: ok`);
