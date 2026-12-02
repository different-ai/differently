# Optional gallery packages

Use the immutable `image@sha256:…` reference from the **Gallery images** Actions run summary in each provider's template mapping. The `sha-<commit>` tag identifies the tested version. First publication uses the registry's default package visibility. The workflow verifies a pull with the repository's Actions token on a fresh runner. A sandbox provider needs its own package access for a private pull, configured through its registry credential mechanism.

| Demo ID | Template | OCI package or operator artifact | Required capability |
| --- | --- | --- | --- |
| `sample-web` | `gallery-web` | `ghcr.io/different-ai/differently-gallery-web` | Exec and protected HTTP to 8080. Pass actual placement fields as pool, region, and sandbox ID to `/opt/gallery/start`. |
| `blender` | `gallery-blender` | `ghcr.io/different-ai/differently-gallery-blender` | Headless exec and artifact retrieval. `/opt/gallery/start` renders the original scene to `/tmp/gallery-render.png` on CPU. |
| `doom` | `gallery-doom` | `ghcr.io/different-ai/differently-gallery-doom` | Exec, desktop graphics and keyboard/mouse, and protected HTTP plus WebSocket transport to 6080 (`/viewer.html`). Starts Freedoom Phase 1. |
| `android` | `gallery-android` | Operator builds target `android` locally | Linux amd64 with usable guest `/dev/kvm`, exec, and protected HTTP plus WebSocket transport to 6080 (`/viewer.html`). |
| `omarchy` | `gallery-omarchy` | Operator prepares a VM/snapshot from the upstream ISO | Arch/Hyprland guest with working graphics, keyboard/mouse, and protected browser streaming. |
| `openwork` | — | OpenWork handoff | API URL, template, project ID, and credential reference. |

The OCI smoke checks exercise the launch commands inside generic Linux containers. Provider approval requires a separate check of template boot, adapter exec, artifact retrieval, and the relevant protected browser transport.

## Build and verify

From the repository root, on a native Linux AMD64 or ARM64 Docker host:

```sh
target=web # or blender or doom
docker build -f examples/gallery/Dockerfile.package --target "$target" -t "gallery:$target" examples/gallery
examples/gallery/smoke.sh "$target" "gallery:$target"
```

The Dockerfile pins the base indexes by digest and the Debian package repositories by timestamp. A build using a later snapshot is a dependency update. The images retain upstream package copyright notices in `/usr/share/doc` on Debian and the Differently Apache-2.0 license and notice under `/opt/gallery`. Blender and the desktop stack are unmodified Debian main packages. The DOOM demo pairs Debian's Chocolate Doom source port with the BSD-licensed Freedoom data. The image includes the corresponding upstream notices and ships Freedoom artwork, maps, audio, and game data.

The exact Debian source package names and versions are in `/opt/gallery/debian-source-versions.txt`. The corresponding original and Debian patch archives are available from [Debian Snapshot](https://snapshot.debian.org/) at the pinned timestamp and from the [Debian source package index](https://sources.debian.org/). See [Chocolate Doom source](https://sources.debian.org/src/chocolate-doom/), [Freedoom source and license](https://sources.debian.org/src/freedoom/), and [Blender source](https://sources.debian.org/src/blender/). The web base is the pinned [Docker Official Python image](https://github.com/docker-library/python), built on [Alpine Linux](https://gitlab.alpinelinux.org/alpine/aports).

## Android operator image

Review Google's [Android SDK terms](https://developer.android.com/studio/terms) and confirm that they cover your use before building. The target downloads the exact Google archives specified in `android-sdk.lock` and checks their published digests. Keep the resulting image in your operator environment.

```sh
docker build -f examples/gallery/Dockerfile.package --platform linux/amd64 --target android \
  --build-arg ACCEPT_ANDROID_SDK_LICENSE=yes -t gallery:android-local examples/gallery
docker run --rm --device /dev/kvm gallery:android-local /opt/gallery/start --check
```

On a compatible host, launch `/opt/gallery/start` in a running sandbox and verify Android completes boot and opens the bundled sample app. Map the local image in the provider only after validating protected viewer access.

## Omarchy operator guest

Use the upstream [Omarchy 4.5.0 x86_64 ISO](https://iso.omarchy.org/omarchy-4.5.0-x86.iso) and [detached signature](https://iso.omarchy.org/omarchy-4.5.0-x86.iso.sig). The [upstream SHA-256](https://iso.omarchy.org/omarchy-4.5.0-x86.iso.sha256) is `5d6288bc57f96f6231719830457582c846a2291985201c36a9a7d1216978b00f`. Follow the [upstream signature instructions](https://omarchy.org/manual/security/) and [installation guide](https://omarchy.org/manual/getting-started/). Install onto a new, empty virtual disk on the intended hypervisor, complete first boot, and configure the provider's display and input transport. A headless launch cannot verify Hyprland graphics. Verify the desktop and keyboard/mouse over the protected browser route, shut down cleanly, and capture that guest as a provider-specific template. Record the ISO SHA-256, VM hardware settings, installed package inventory, and provider snapshot ID with the template for repeatability. This guest can include software and content with separate redistribution terms, so the gallery workflow does not ship it.
