# Try a sandbox workload contract

[gallery.json](gallery.json) describes five optional sandbox launches and one OpenWork handoff. The installer and launcher can load it without knowing how providers name images or snapshots.

## Launcher behavior

- Start only after an explicit user action and placement review. Find the exact logical template and intersect its **explicit image mappings** with the deployment's verified pool list for all the demo's `requirements`. An empty intersection displays `unavailableReason` plus any concrete local reason, such as a failed KVM probe, missing mapping or absent gateway. These requirement names are gallery acceptance checks. The names in `capabilities` are Differently API capabilities.
- Use the chosen pool in `placement.allowedPools`, the current project, the listed resources and TTL, and label the run `differently.gallery=<id>`. Require preview to accept the request. A missing template or pool mapping disables launch. An image name, another placement, or a native URL is never an automatic fallback.
- Read `id`, `pool` and `region` from the running sandbox. Display that placement. Substitute `{pool}`, `{region}` and `{sandboxId}` as whole arguments, using `Not reported` for a missing region. Execute `command` once per sandbox as an argument vector. A prepared snapshot with no command starts its workload at guest boot. A remote command that returns before its service is ready needs a bounded readiness check: for HTTP use `/ready`, for desktops wait for a viewer connection and its first frame. Use a finite exec timeout for Android boot or Blender rendering.
- For a port, ask explicitly for `mode: gateway`. Combine the returned HTTPS origin with `port.path` while retaining the access query for the initial browser request. The gateway redeems the grant before the viewer loads same-origin assets and opens its WebSocket. Treat grant URLs and cookies as credentials. A failed route is a launch error. For an `output`, transfer the named file only after the command succeeds.
- Make **Stop demo** available as soon as the sandbox ID is allocated, including during boot or after an error. Stop calls sandbox **delete** and polls for `terminated` (plain stop leaves an instance that can resume). Verify the backing instance disappears and previously authorized routes return 404. Close the viewer on stop. Gateway revocation gates new handshakes. An existing upgraded connection closes when the guest and listener exit. TTL is the fallback if the launcher disappears.
- For `kind: integration` show the handoff without creating a sandbox or reading credential values. Keep integration setup and rollout in OpenWork.

The launcher can accept pool verification as an installation-side JSON object keyed by demo ID and pool name. Each record binds the result to the exact template image or snapshot, and lists the requirements observed on that pool. Compare `image` with the current template mapping before offering launch. An empty object represents a deployment without verified mappings.

```json
{
  "sample-web": {
    "example-pool": {
      "image": "registry.example/gallery-web@sha256:REPLACE_WITH_VERIFIED_DIGEST",
      "requirements": ["protected-http"],
      "evidence": "operator-recorded-acceptance-run"
    }
  }
}
```

The template mappings belong to the installation. [templates.example.yaml](templates.example.yaml) shows where to put the digests from approved registries. Record passing pools with the exact tested image or VM snapshot, gateway and placement evidence. Remove the verification when any of those dependencies change.

## Reproduce the workloads

Build an OCI target from this directory. Use the same committed workload source, base digests and Debian archive timestamp in [Dockerfile](Dockerfile). After an authorized build and registry upload, capture the **resulting** image digest and use it in the template mapping. The gallery disables entries with no verified mapping.

```sh
docker build --target web -t differently-gallery-web:local .
docker build --target blender -t differently-gallery-blender:local .
docker build --target doom -t differently-gallery-doom:local .
docker build --platform linux/amd64 --target android -t differently-gallery-android:local .
```

### Sample web app

Map one logical template, `gallery-web`, to the pinned workload on each eligible pool. With the CLI pointed at an approved gateway deployment, run `python3 smoke-web.py azure --browser` and `python3 smoke-web.py gcp --browser` separately using the actual pool names. The optional macOS browser pause copies a short-lived bearer grant to the clipboard so it can be opened privately. Compare the rendered identity against the running record and authenticated provider inventory. Click **Count taps**, capture the clean page, then resume the check to confirm deletion and route closure. Keep grants out of screenshots and logs. Confirm absence in the provider inventory independently.

### Android

Use a dedicated suitable Linux x86-64 worker. For the direct host-container route, pass only `/dev/kvm` and grant the container user access to the device. Start by testing the **same emulator image** that would be mapped in Differently:

```sh
docker run --rm --platform linux/amd64 --device /dev/kvm \
  --entrypoint /opt/gallery/start differently-gallery-android:local --check
```

Inside a microVM, first establish nested virtualization for the guest, then repeat the in-container check there. Host KVM, an outer VM backed by KVM, and KVM usable inside the intended container are three distinct configurations.

The [SDK lock](android-sdk.lock) pins emulator 37.3.10, the API 35 default x86-64 system image revision 2 and platform-tools 37.0.3 with Google's archive checksums. Review the platform terms before mirroring an SDK-derived image. The container builds an original offline Android activity from [source](android/SampleActivity.java) using the [pinned build SDK](android/build-sdk.lock). The APK is signed with a disposable demo key. The startup script installs it over private ADB and opens the activity. Confirm it renders on this exact guest image. Click **Count taps** through the gateway viewer and capture the incremented counter. Keep ADB, emulator console and raw RFB private. Expose only port 6080. Check actual browser network traffic for HTTPS viewer/assets and a same-origin WSS 101 on `/websockify`, followed by RFB frames and input. This recipe uses RFB pixels and input over WebSocket, with no separate WebRTC signaling or media route. Confirm viewer disconnect, backend removal and 404 after Stop.

### Omarchy

Prepare a UEFI Arch guest using the [Omarchy 4.5.0 x86-64 ISO](https://iso.omarchy.org/omarchy-4.5.0-x86.iso), SHA-256 `5d6288bc57f96f6231719830457582c846a2291985201c36a9a7d1216978b00f`. Verify the checksum and [upstream signature](https://iso.omarchy.org/omarchy-4.5.0-x86.iso.sig) before installing. Capture the prepared guest as a provider-specific immutable image or snapshot. Record the source ISO, guest packages and version, snapshot identifier, graphics device and pool. Configure a dedicated guest session with Hyprland and a compatible RFB server, such as a verified WayVNC build bound to loopback. Serve the gallery viewer and its noVNC assets on the single protected gateway port. Verify Hyprland's actual compositor and outputs in the guest, then open a terminal through the viewer and type a harmless command. Capture real output and test Stop. The installation must boot the prepared guest with working graphics and input before mapping `gallery-omarchy`.

### DOOM

Use [Freedoom](https://freedoom.github.io/) data from Debian main and the GPL [Chocolate Doom](https://github.com/chocolate-doom/chocolate-doom) engine. Preserve the packaged copyright and license files. The image includes neither the original commercial IWAD nor its assets. If publishing the image, meet the engine's source distribution requirements for the shipped Debian binaries. The recipe launches Freedoom Phase 1 in an isolated X display. Open the protected port 6080 viewer. Send movement keys and verify changed frames, collect a clean screenshot, then verify viewer disconnect and shutdown. Raw RFB binds to loopback.

### Blender

The headless demo renders a 640 × 480 PNG using two CPU threads. On a verified pool, run `/opt/gallery/start` with enough time for a CPU render, then retrieve `/tmp/gallery-render.png` with `differently sandbox files get ID /tmp/gallery-render.png ./gallery-render.png`. Check the PNG dimensions and delete the sandbox. Offer interactive Blender only on a separate mapping with verified graphics, input and protected desktop streaming.

### OpenWork

Pass the Differently API URL reachable by the runner, its project ID, an operator-confirmed computer template and a reference to a project-scoped credential in the runner's secret store. Resolve the reference in OpenWork. Use [openwork-request.json](openwork-request.json) as an example for `POST /v1/sandboxes` with the runner's authorization and a fresh per-job `Idempotency-Key`. Replace the example project, template, and sandbox key with the actual job values. Confirm exec, file transfer, and protected endpoint support for the chosen template. OpenWork owns the run and calls delete at the end. See the [OpenWork provider contract](../../docs/guides/openwork.md).

See [verification and pending checks](VERIFICATION.md) before enabling any deployment mapping.
