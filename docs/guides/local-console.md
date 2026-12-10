# The local console

`differently console` serves the local console from the CLI on your machine,
for as long as the command runs. It uses the CLI's connection and key, your
own cloud sign-ins and your setup file, and listens on 127.0.0.1 only. The
[quickstart](quickstart.md) opens it for the first time; this page covers how
it opens, how an agent shows you a screen in it, and the address of each
screen.

## How it opens

```bash
differently console
```

The console opens as an app does: in a window of its own, with no tabs and no
address bar, titled with the screen it shows. Differently bundles no browser.
It asks a Chromium-family browser you already have (Chrome, Edge, Brave or
Chromium, looked for in that order on macOS, Linux and Windows) to open the
console in its app mode, with a profile folder made for this run. That
browser runs apart from the one you use: none of your tabs, extensions or
sign-ins are in it, and an agent's own browser is never involved. Links to
other sites open in that window's browser.

| Command | What opens |
|---|---|
| `differently console` | A window of its own. With none of those browsers installed, a tab in your default browser |
| `differently console --window browser` | A tab in your default browser |
| `differently console --no-open` | Nothing. The command prints the link for you to open on the same machine |
| `differently console --start` | The same window, on the tour (`/tour`) |
| `differently console --demos` | The same window, on **Try a sandbox** (`/demos`) |
| `differently console` while one runs | Nothing new: the running console's window comes forward, and the command exits |
| `differently console show SCREEN` | The running console's window, moved to that screen ([below](#show-a-screen-from-the-terminal)) |

The command keeps running while you use the console. Ctrl-C stops it,
closes the window it opened and deletes the window's profile folder.
Closing the window does not stop the command: `differently console` or
`differently console show` opens it again.

One console runs per machine. A running console records its address in
`~/.differently/console.json`, readable by you alone, so a second
`differently console` brings its window forward instead of starting another.
A second one starts only when you ask for what the running one cannot give:
another `--port`, another setup file with `-f`, `--no-open`, or practice
mode when the running one is not in it (or the reverse). When port 7878 is
taken by another program and no `--port` is given, the console picks a free
port.

<!-- Remove this note in the release that ships `differently console show` (the first after v0.1.0-rc.10); do not bump its version. -->
Version note: `differently console show`, one console per machine and the
window's own profile folder are newer than `v0.1.0-rc.10`. If
`differently --version` prints that version or an older one:

- `differently console show` is not there. Open the screen from the
  console's menu.
- A second `differently console` starts a second console. When port 7878
  is taken it stops and asks for another, so give it `--port 0`.
- The window uses your browser's own profile.
- The command prints the session link every time it starts.

The console serves a web app manifest and icons with the Differently name
and mark, which the window and a browser's own "install this site as an app"
use. The window that `differently console` opens is the browser's: on macOS
the Dock shows the browser's icon for it.

## Show a screen from the terminal

`differently console show` moves the running console's window to a screen,
brings it to the front, and can outline one thing on the screen. It is how a
coding agent that works in the terminal shows you what it means: what is
connected, what you have deployed, or where to change a setting.

```bash
differently console show configuration openwork --highlight Domain
```

| Argument | What it is |
|---|---|
| `SCREEN` | `summary`, `projects`, `new-project`, `create-sandbox`, `machine`, `cloud`, `cloud-secrets`, `installation`, `setup-file`, `providers`, `demos`, `plans` or `tour`; or, with a project after it, `overview`, `configuration`, `deployments`, `health`, `costs`, `activity`, `sandboxes` or `create-sandbox`; or any [address](#addresses), such as `/projects/prj_123/configuration?review=1`. With none, the summary |
| `PROJECT` | The project's name, or its ID from `differently project list` |
| `--highlight WORDS` | Outline the first thing on the screen whose words match, such as a field's label, a project's name or a tool: the window scrolls to it, opens the section it is folded in, and outlines it for a few seconds |

The window that was last in focus moves, and answers with where it is and
what it outlined. With no window open, the console opens one at the screen.
With `-o json` the answer has `path`, `title`, `window` (`moved` or
`opened`), `answered`, `raised`, `found` and `label`, with `ok`, `exit`,
`reasons` and `next` like the [other commands agents drive](agents.md#wait-and-read-json-instead-of-loops-and-words).
The command exits 1 when no console runs (`next` is `differently console`),
when the window does not answer within a few seconds, and when nothing on
the screen matches `--highlight`, so an agent can try the words the screen
uses.

The command never holds the session's token. The record gives it a second
token, which opens the console's control routes and nothing else: not a
screen, and not the API the screens use. Each screen keeps one event stream
open to the console, which is how a show reaches it.

On macOS the window comes to the front: the console asks AppKit to activate
the window's browser by its process ID, which needs no permission. On Linux
and Windows the window moves to the screen, and stays where the window
manager puts it; `raised` is false. A tab in the default browser, opened
when no app-mode browser is installed, is moved but never raised.

## The session link

When a window opened, the command prints its address without a token:

```text
Local console: opened in its own window at http://127.0.0.1:7878/
```

Whoever reads the command's output, such as an agent that started it, has
no use for a token: the window is brought back with `differently console`
or `differently console show`. With `--no-open`, or when no window could
open, the command prints a link that carries one instead:

```text
Local console: http://127.0.0.1:7878/?token=…
```

The link authorizes this session, so keep it private. Opening it sets a
cookie that scripts cannot read and redirects to the same page without the
token, so the token is not in the address, the window title or the history.
The link works on any page's address (`/projects?token=…`), and for as long
as the command runs.

The window the command opens itself is given a different address, with a
code that works once. A browser's command line can be read by other users of
the machine, and a window can show its address while it loads; by the time
either is seen the code opens nothing.

## Addresses

Every screen and every step has a path. A path can be bookmarked, reloaded
and reached with Back and Forward, and an address the console does not have
is a 404 page.

| Path | Screen |
|---|---|
| `/` | **Summary**: connections and projects |
| `/tour` | The tour, also under **Help → Replay tour** |
| `/projects` | **Projects** |
| `/projects/new` | Project setup for a new project |
| `/projects/{id}` | One project: **Overview**, what it is for and what deploying creates, reuses and costs |
| `/projects/{id}/configuration` | Where the project runs, what it is set to, and the editor its updates start from. `?review=1` opens the review |
| `/projects/{id}/deployments` | The project's releases: the last attempt, the running release and each component's readiness |
| `/projects/{id}/health` | Whether what runs in the cluster is healthy, under strain or failing, and which component or node is the cause: CPU, memory, restarts and node conditions, read with `kubectl` |
| `/projects/{id}/costs` | The estimate of what is deployed, of the saved plan, and the difference by component |
| `/projects/{id}/activity` | The timeline of plan changes and deployments, with recent events and logs. `?revision=N` or `?component=ID` opens one |
| `/projects/{id}/sandboxes` | The project, with its sandboxes listed |
| `/projects/{id}/sandboxes/new` | **Create sandbox** in the project |
| `/projects/{id}/add` | Project setup for a project with no environment yet: the Start step |
| `/projects/{id}/add/{start}` | A start chosen on the project's page (`sandboxes`, `openwork` or `custom`): opens that start's first step |
| `/projects/{id}/add/{start}/{step}` | A later step: `provider`, `configuration` or `review` for `openwork` and `custom`, `capacity` for `sandboxes` |
| `/projects/{id}/plans/{name}` | A plan saved for the project |
| `/plans?file=PATH` | A saved plan that no project owns, by its setup file |
| `/plans` | The plan of the open installation, or project setup when there is none |
| `/sandboxes/new` | **Create sandbox** with no project chosen |
| `/providers/setup` | **Set up providers**, the install wizard's pages (`?cloud=gcp`, `?provider=daytona` choose where it starts) |
| `/cloud`, `/cloud/secrets` | **Cloud resources**, **Cloud secrets** |
| `/machine` | **This machine** |
| `/settings/installation`, `/settings/setup-file` | **Installation**, **Setup file** |
| `/demos` | **Try a sandbox** |
| `/dashboard/#…` | The built-in dashboard's pages, which keep their own addresses |

Without a server to hold projects, project setup plans on this machine only,
and its steps are under `/projects/new/{start}/{step}`.

Project setup keeps your answers for the tab you started in. A step opened
from a link in another tab has none of the answers before it, so it opens at
the earliest step that still needs one. **Create sandbox** and **Set up
providers** keep their place when reloaded, and have one address for all of
their steps.

## Practice mode

`differently console --practice` is the same console against simulated
clouds, clusters and tools, to go through setup and deployment with nothing
created or billed. Every page carries a banner that says so, and its files
stay in a practice folder a normal run never reads.
[What it simulates and what it cannot tell you](quickstart.md#practice-the-setup-without-a-cloud).

## What it does not cover yet

- The window is opened on macOS in tests and by hand with Chrome: its own
  profile, coming to the front, `differently console show` moving it and
  outlining what was asked, a second `differently console` bringing it
  forward, and Ctrl-C closing it and deleting the profile were checked on
  macOS 26 with Chrome. Edge, Brave and Chromium, and Linux and Windows,
  are found and started the same way but have not been run by hand.
- Bringing the window to the front is built for macOS only.
- `--highlight` matches words on the screen as drawn; it was checked by hand
  on **This machine**, **Set up providers** and the summary, not on every
  screen.
- Installing the console as an app from the browser, and the icon the
  taskbar shows on Windows and Linux, have not been checked by hand.
