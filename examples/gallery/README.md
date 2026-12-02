# Sandbox gallery workloads

This folder holds the workloads behind **Try a sandbox**: the catalog, the
images and the checks that decide whether a demo may run on a pool.

| File | Use |
| --- | --- |
| [gallery.json](gallery.json) | The full catalog: five sandbox demos and one OpenWork handoff, all disabled. Copy it into `demoGallery` in `config.yaml`, or `config.demoGallery` in Helm values. |
| [IMAGES.md](IMAGES.md), [Dockerfile.package](Dockerfile.package), [images.lock.json](images.lock.json) | The published images, how to build and verify them, and their digests. |
| [templates.example.yaml](templates.example.yaml) | Where the image digests go in a setup file. |
| [smoke-web.py](smoke-web.py) | A check of the web demo through the browser gateway on one pool. |
| [VERIFICATION.md](VERIFICATION.md) | What has been verified and what is pending before any pool mapping is enabled. |

The launcher itself is part of Differently: `differently console --demos`, or
`differently demos` from a terminal. [Try a sandbox](../../docs/guides/demo-launcher.md)
describes how it places a demo, opens it and stops it.

## Enable a demo

1. Map the demo's logical template (for example `gallery-web`) to an image or
   snapshot on each pool you approve, by digest. See
   [templates.example.yaml](templates.example.yaml) and
   [baselines](../../docs/guides/baselines.md).
2. Run the demo's acceptance check below on each of those pools.
3. Record a passing pool under `verification`, bound to the exact image you
   tested, then set `enabled: true` on the demo.

```json
{
  "verification": {
    "sample-web": {
      "example-pool": {
        "image": "registry.example/gallery-web@sha256:REPLACE_WITH_VERIFIED_DIGEST",
        "requirements": ["protected-http"],
        "evidence": "operator-recorded-acceptance-run"
      }
    }
  }
}
```

The launcher offers a pool only when its record names the template's current
image and every one of the demo's `requirements`. Requirement names are your
acceptance checks; `capabilities` are Differently API capabilities. Remove a
record when the image, the runtime or the route changes. A demo with no
matching record shows its `unavailableReason`.

A browser demo opens with **Open locally**, a forward on `127.0.0.1` through
your authenticated connection. **Publish link** uses the
[browser gateway](../../deploy/gateway/README.md) and needs a pool that
advertises `ports.expose`. Keep ADB, emulator consoles and raw RFB on loopback
in the guest: expose only the demo's port.

## Build the images

[IMAGES.md](IMAGES.md) lists the published images and builds them from
[Dockerfile.package](Dockerfile.package). After your own build and upload, map
the **resulting** digest, never a tag.

## Acceptance checks

### Sample web app

Map one logical template, `gallery-web`, to the pinned workload on each eligible pool. Run `differently demos launch sample-web --pool POOL`, then `differently demos open SANDBOX_ID`, and check that the page shows the same pool, region and sandbox ID as `differently demos status`. For a pool that will offer **Publish link**, also point the CLI at a deployment with the browser gateway and run `python3 smoke-web.py azure --browser` and `python3 smoke-web.py gcp --browser` separately using the actual pool names. The optional macOS browser pause copies a short-lived bearer grant to the clipboard so it can be opened privately. Compare the rendered identity against the running record and authenticated provider inventory. Click **Count taps**, capture the clean page, then resume the check to confirm deletion and route closure. Keep grants out of screenshots and logs. Confirm absence in the provider inventory independently.

### Android

Use a dedicated suitable Linux x86-64 worker. For the direct host-container route, pass only `/dev/kvm` and grant the container user access to the device. Start by testing the **same emulator image** that would be mapped in Differently:

```sh
docker run --rm --platform linux/amd64 --device /dev/kvm gallery:android-local /opt/gallery/start --check
```

Build `gallery:android-local` as [IMAGES.md](IMAGES.md#android-operator-image) describes.

Inside a microVM, first establish nested virtualization for the guest, then repeat the in-container check there. Host KVM, an outer VM backed by KVM, and KVM usable inside the intended container are three distinct configurations.

The [SDK lock](android-sdk.lock) pins emulator 37.3.10, the API 35 default x86-64 system image revision 2 and platform-tools 37.0.3 with Google's archive checksums. Review the platform terms before mirroring an SDK-derived image. The container builds an original offline Android activity from [source](android/SampleActivity.java) using the [pinned build SDK](android/build-sdk.lock). The APK is signed with a disposable demo key. The startup script installs it over private ADB and opens the activity. Confirm it renders on this exact guest image. Open the viewer with **Open locally**, click **Count taps** and capture the incremented counter. Keep ADB, emulator console and raw RFB private. Expose only port 6080. Check the browser's traffic for a same-origin WebSocket upgrade on `/websockify`, followed by RFB frames and input. Repeat over **Publish link** if the pool will offer it. This recipe uses RFB pixels and input over WebSocket, with no separate WebRTC signaling or media route. After **Stop demo**, confirm the viewer disconnects, the backend instance is gone and a published link returns 404.

### Omarchy

Prepare a UEFI Arch guest using the [Omarchy 4.5.0 x86-64 ISO](https://iso.omarchy.org/omarchy-4.5.0-x86.iso), SHA-256 `5d6288bc57f96f6231719830457582c846a2291985201c36a9a7d1216978b00f`. Verify the checksum and [upstream signature](https://iso.omarchy.org/omarchy-4.5.0-x86.iso.sig) before installing. Capture the prepared guest as a provider-specific immutable image or snapshot. Record the source ISO, guest packages and version, snapshot identifier, graphics device and pool. Configure a dedicated guest session with Hyprland and a compatible RFB server, such as a verified WayVNC build bound to loopback. Serve the gallery viewer and its noVNC assets on port 6080, the only port the demo exposes. Verify Hyprland's actual compositor and outputs in the guest, then open a terminal through the viewer and type a harmless command. Capture real output and test Stop. The installation must boot the prepared guest with working graphics and input before mapping `gallery-omarchy`.

### DOOM

Use [Freedoom](https://freedoom.github.io/) data from Debian main and the GPL [Chocolate Doom](https://github.com/chocolate-doom/chocolate-doom) engine. Preserve the packaged copyright and license files. The image includes neither the original commercial IWAD nor its assets. If publishing the image, meet the engine's source distribution requirements for the shipped Debian binaries. The recipe launches Freedoom Phase 1 in an isolated X display. Open the port 6080 viewer with **Open locally**. Send movement keys and verify changed frames, collect a clean screenshot, then verify viewer disconnect and shutdown. Raw RFB binds to loopback.

### Blender

The headless demo renders a 640 × 480 PNG using two CPU threads. On a verified pool, run `/opt/gallery/start` with enough time for a CPU render, then retrieve `/tmp/gallery-render.png` with `differently sandbox files get ID /tmp/gallery-render.png ./gallery-render.png`. Check the PNG dimensions and delete the sandbox. Offer interactive Blender only on a separate mapping with verified graphics, input and protected desktop streaming.

### OpenWork

Pass the Differently API URL reachable by the runner, its project ID, an operator-confirmed computer template and a reference to a project-scoped credential in the runner's secret store. Resolve the reference in OpenWork. Use [openwork-request.json](openwork-request.json) as an example for `POST /v1/sandboxes` with the runner's authorization and a fresh per-job `Idempotency-Key`. Replace the example project, template, and sandbox key with the actual job values. Confirm exec, file transfer, and protected endpoint support for the chosen template. OpenWork owns the run and calls delete at the end. See the [OpenWork provider contract](../../docs/guides/openwork.md).

See [verification and pending checks](VERIFICATION.md) before enabling any deployment mapping.
