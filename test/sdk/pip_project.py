"""What test/sdk/check.sh runs in the environment it installed the Python
package into: a sandbox against the local dev server, with no key and no
project."""

import os
import platform
from importlib.metadata import version
from pathlib import Path

import differently
from differently import Differently, DifferentlyError


def expect(what, got, want):
    if got != want:
        raise SystemExit("%s: got %r, want %r" % (what, got, want))


expect("__version__", differently.__version__, os.environ["EXPECT_VERSION"])
expect("the package's version", version("differently-sdk"), os.environ["EXPECT_VERSION"])
expect("py.typed", (Path(differently.__file__).parent / "py.typed").is_file(), True)

client = Differently()
with client.sandboxes.create() as sandbox:
    result = sandbox.exec("echo hello from pip")
    expect("exit code", result.exit_code, 0)
    expect("stdout", result.stdout.strip(), "hello from pip")
    sandbox.files.write("note.txt", "hi")
    expect("the file", sandbox.files.read_text("note.txt"), "hi")
    streamed = "".join(ev.data for ev in sandbox.exec_stream("echo streamed") if ev.type == "stdout")
    expect("the stream", streamed.strip(), "streamed")
try:
    client.sandboxes.get("sbx_missing")
except DifferentlyError as err:
    expect("error code", err.code, "not_found")
else:
    raise SystemExit("a missing sandbox was found")
print("differently-sdk %s on Python %s: ok" % (version("differently-sdk"), platform.python_version()))
