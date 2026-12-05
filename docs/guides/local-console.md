# The local console

`differently console` serves the local console from the CLI on your machine,
for as long as the command runs. It uses the CLI's connection and key, your
own cloud sign-ins and your setup file, and listens on 127.0.0.1 only. The
[quickstart](quickstart.md) opens it for the first time; this page covers how
it opens and the address of each screen.

## How it opens

```bash
differently console
```

The console opens as an app does: in a window of its own, with no tabs and no
address bar, titled with the screen it shows. Differently bundles no browser.
It asks a Chromium-family browser you already have (Chrome, Edge, Brave or
Chromium, looked for in that order on macOS, Linux and Windows) to open the
console in its app mode. Links to other sites open in that browser as usual.

| Command | What opens |
|---|---|
| `differently console` | A window of its own. With none of those browsers installed, a tab in your default browser |
| `differently console --window browser` | A tab in your default browser |
| `differently console --no-open` | Nothing. The command prints the link for you to open on the same machine |
| `differently console --start` | The same window, on the tour (`/tour`) |
| `differently console --demos` | The same window, on **Try a sandbox** (`/demos`) |

The command keeps running while you use the console, and Ctrl-C stops it.
Closing the window does not stop the command, and stopping the command does
not close the window: the window then shows that the console no longer
answers.

The console serves a web app manifest and icons with the Differently name
and mark, which the window and a browser's own "install this site as an app"
use. The window that `differently console` opens is the browser's: on macOS
the Dock shows the browser's icon for it.

### The session link

The command prints one link:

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

- The window is opened on macOS in tests and by hand with Chrome. Edge, Brave
  and Chromium, and Linux and Windows, are found and started the same way but
  have not been run by hand.
- A browser that has never been started shows its own first-run questions
  before the window.
- Installing the console as an app from the browser, and the icon the
  taskbar shows on Windows and Linux, have not been checked by hand.
