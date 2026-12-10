set -eu
if [[ -c /dev/kvm ]]; then echo 'Worker: /dev/kvm present'; else echo 'Worker: /dev/kvm absent'; fi
lscpu | awk '/^Virtualization|^Hypervisor/{print}'
curl -fsSL --retry 3 https://get.k3s.io -o /tmp/dly-k3s-install
sudo env INSTALL_K3S_VERSION='v1.36.5+k3s1' sh /tmp/dly-k3s-install server --disable traefik --disable servicelb
# Registration may lag the systemd service's first API response.
for attempt in $(seq 1 45); do
  if [ -n "$(sudo k3s kubectl get nodes -o name 2>/dev/null)" ]; then
    sudo k3s kubectl wait node --all --for=condition=Ready --timeout=180s
    exit
  fi
  sleep 2
done
echo 'The worker did not register with k3s.' >&2
exit 1
