# OpenSandbox charts (vendored)

The install wizard's **Install OpenSandbox** step (`differently setup install`,
`differently setup install prepare install-opensandbox`) installs these
charts into a Kubernetes cluster that has no OpenSandbox server yet.
OpenSandbox publishes no Helm repository, so the charts are copied here and
embedded in the CLI.

- Source: <https://github.com/opensandbox-group/OpenSandbox>, `manifests/charts/{base,controller,server}`
- Commit: `62a64f0b48cdd6b410f36e53c74dc7559c87719a` (OpenSandbox 1.2.0), the same commit the
  [cross-cloud demo](../demo/cross-cloud/README.md) ran
- License: Apache-2.0, in [LICENSE](LICENSE). Only the generated `README.md.gotmpl` files were left out.

Do not edit the charts here. To upgrade, copy the three directories from a
new commit, update the commit above and `openSandboxRelease` with the image
digests from that release's BOM (`<version>.yaml` on its GitHub release) in
`cmd/differently/install_opensandbox.go`, and run the install wizard tests.
