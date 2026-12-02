# Differently on Azure and Google Cloud

One Differently control plane in GCP uses SQLite on a persistent claim. Its two private pools use OpenSandbox's Kubernetes runtime, which runs containers that share the worker's kernel. Both pools apply the same egress allowlist and use OpenSandbox Secure Access gateways. The presenter reaches the two signed URLs through laptop-local forwards.

The demo uses k3s v1.36.5+k3s1 and OpenSandbox 1.2.0, pinned to source commit `62a64f0b48cdd6b410f36e53c74dc7559c87719a` and the image digests in the values files. The control image and CLI come from Differently commit `c872150230d1b139c31f5bb3d2cc66e87522f2e9`. The published RC predates the placement preview and the pool-drain fix this demo exercises.

## Presenter script

Run these after [bringing up the demo](#bring-up).

1. Show the two contexts, releases and pool health. The GCP context hosts the Differently release. Each context has its own runtime and gateway.

   ```bash
   kubectl config get-contexts
   helm list --all-namespaces --kube-context demo-gcp
   helm list --all-namespaces --kube-context demo-azure
   differently console -o json | jq '{version,installation,store,pools}'
   differently capabilities
   differently cloud inventory -o json | jq '{coverage,resources}'
   ```

   Match the installation ID to the ownership tags. If Cloud Asset Inventory is disabled, the GCP coverage row reports a failed scan. Read the trial VM and disk directly with `gcloud compute instances describe` and `gcloud compute disks describe`.

2. Run the demo once with a pause before the routing switch. It previews and creates the same request shape on both pools. The JSON report records Differently's pool and region and the ID from each backend's authenticated list. It requires the operator environment documented below and Chrome or Chromium for the browser assertion.

   ```bash
   python3 "$demo/verify.py" "$session" --cli "$session/bin/differently" \
     --chrome "$CHROME_EXECUTABLE" --pause-before-switch
   ```

3. In another terminal, read the two signed URLs from the private session and open them in your browser. Expect **Differently sandbox · GCP · us-central1** and **Differently sandbox · Azure · eastus**. On macOS, `open "$(cat "$session/gcp-browser-url")"` opens the GCP link. Replace `gcp` with `azure` for the second link. The URL is a bearer link. It requires the presenter forwards and no Differently API key. Signed links have a 900-second expiry, and deleting a sandbox removes the backend serving its link. Keep actual links out of shared logs.

4. Show the policy and proof before continuing the script.

   ```bash
   sed -n '/egress: allowlist/,+1p' "$demo/control.yaml"
   jq '.pools | map_values({region,backendID,preview,browser,egress})' "$session/demo-result.json"
   ```

   To show the policy injected into the actual pod, print only its egress rules. Run the following for `cloud=gcp` and `cloud=azure`.

   ```bash
   cloud=gcp
   backend=$(jq -er --arg cloud "$cloud" '.pools[$cloud].backendID' "$session/demo-result.json")
   kubectl --context "demo-$cloud" -n opensandbox get pods -o json |
     jq -r --arg backend "$backend" '
       .items[] | select(any(.metadata.ownerReferences[]?; .name == $backend)) |
       .spec.containers[] | select(.name == "egress") |
       .env[] | select(.name == "OPENSANDBOX_EGRESS_RULES") | .value'
   ```

   The controlled `allowed` and `denied` HTTPS fixtures live in each trial cluster at distinct Service IPs. Both return 200 from the control pod. Inside each sandbox the expected output is `allowed HTTPS 200`, a DNS denial for the denied hostname, a TCP timeout at the denied Service IP, then `allowed HTTPS 200` again.

5. Press Enter. The script runs `differently admin pool use azure`, creates a third sandbox without a pool constraint, and confirms it runs in Azure while the other two stay running in their original pools. Review `jq .switch "$session/demo-result.json"`.

6. Terminate the demo sandboxes and verify each is absent from both OpenSandbox backends.

   ```bash
   python3 "$demo/verify.py" "$session" --cli "$session/bin/differently" --cleanup
   differently admin verify-audit -o json
   ```

## Bring up

Use approval for the two specific cloud targets, lifetime, and spend. The verified run used Azure East US D2s v6 and GCP e2-standard-2 in `us-central1-a`. Both workers had a 64 GB boot disk and one public IPv4 for operator SSH. No public HTTP ingress was created. Require an SSH CIDR scoped to the presenter. Set a new trial name each time and run teardown as soon as the demo ends.

### Build and provision

From the repository root, set the selected cloud identities and a unique name. Example commands assume Bash, Helm, kubectl, both cloud CLIs, Go, Docker Buildx, OpenSSL, jq, Python 3, and Chrome or Chromium.

```bash
umask 077
export demo="$PWD/deploy/demo/cross-cloud"
export session="$(mktemp -d /tmp/differently-cloud-demo.XXXXXX)"
export subscription=REPLACE_WITH_APPROVED_AZURE_SUBSCRIPTION_ID
export project=REPLACE_WITH_APPROVED_GCP_PROJECT_ID
export trial=dly-demo-replace
export operator_cidr=REPLACE_WITH_YOUR_PUBLIC_IP/32
export CHROME_EXECUTABLE='/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'
# Set trial to a fresh lowercase name of 18 characters or fewer.
"$demo/build" "$session"
ssh-keygen -q -t ed25519 -N '' -f "$session/trial-ssh"
printf 'experiment:%s\n' "$(cat "$session/trial-ssh.pub")" > "$session/gcp-metadata"

az group create --subscription "$subscription" --name "$trial" --location eastus \
  --tags managed-by=differently purpose=dual-demo -o none
az deployment group create --subscription "$subscription" --resource-group "$trial" \
  --name "$trial" --template-file "$demo/azure.json" \
  --parameters "prefix=$trial" "operatorCIDR=$operator_cidr" "publicKey=@$session/trial-ssh.pub"

gcloud compute networks create "$trial" --project="$project" --subnet-mode=custom --quiet
gcloud compute networks subnets create "$trial" --project="$project" --network="$trial" \
  --region=us-central1 --range=10.90.120.0/26 --quiet
gcloud compute firewall-rules create "$trial-ssh" --project="$project" --network="$trial" \
  --allow=tcp:22 --source-ranges="$operator_cidr" --target-tags="$trial" --quiet
gcloud compute instances create "$trial" --project="$project" --zone=us-central1-a \
  --subnet="$trial" --tags="$trial" --machine-type=e2-standard-2 \
  --image-project=ubuntu-os-cloud --image=ubuntu-2404-noble-amd64-v20261130 \
  --boot-disk-size=64GB --boot-disk-type=pd-balanced --no-service-account --no-scopes \
  --metadata=block-project-ssh-keys=TRUE \
  --metadata-from-file="ssh-keys=$session/gcp-metadata,startup-script=$demo/gcp-start.sh" \
  --labels=managed-by=differently,purpose=dual-demo --max-run-duration=4h \
  --instance-termination-action=DELETE --quiet

export azure_ip="$(az network public-ip show --subscription "$subscription" -g "$trial" -n "$trial-ip" --query ipAddress -o tsv)"
export gcp_ip="$(gcloud compute instances describe "$trial" --project="$project" --zone=us-central1-a --format='value(networkInterfaces[0].accessConfigs[0].natIP)')"
export gcp_private="$(gcloud compute instances describe "$trial" --project="$project" --zone=us-central1-a --format='value(networkInterfaces[0].networkIP)')"
```

### Connect and install

Obtain the VM host keys from the providers before connecting. If GCP serial output has no host key yet, repeat the read after cloud-init finishes. Some images print only the SSH host fingerprints. In that case, obtain the ED25519 fingerprint from the authenticated GCP serial command, fetch the public key into a temporary file with `ssh-keyscan -t ed25519 "$gcp_ip"`, and compare `ssh-keygen -lf` against that fingerprint. Use the scanned key as `known-gcp` only after the fingerprints match.

```bash
az vm run-command invoke --subscription "$subscription" -g "$trial" -n "$trial-vm" \
  --command-id RunShellScript --scripts 'cat /etc/ssh/ssh_host_ed25519_key.pub' \
  --query 'value[].message' -o tsv |
  awk -v ip="$azure_ip" '$1=="ssh-ed25519"{print ip,$1,$2}' > "$session/known-azure"
gcloud compute instances get-serial-port-output "$trial" --project="$project" \
  --zone=us-central1-a --port=1 --quiet |
  awk -v ip="$gcp_ip" '$1=="ssh-ed25519"{print ip,$1,$2}' > "$session/known-gcp"
test -s "$session/known-azure" && test -s "$session/known-gcp"

connect() {
  local cloud=$1 ip=$2
  shift 2
  ssh -o StrictHostKeyChecking=yes -o "UserKnownHostsFile=$session/known-$cloud" \
    -o IdentitiesOnly=yes -o ExitOnForwardFailure=yes -i "$session/trial-ssh" "$@" "experiment@$ip"
}
connect azure "$azure_ip" -M -S "$session/azure.sock" -fN -L 127.0.0.1:16443:127.0.0.1:6443
connect gcp "$gcp_ip" -M -S "$session/gcp.sock" -fN -L 127.0.0.1:26443:127.0.0.1:6443 \
  -R "$gcp_private:18091:127.0.0.1:18090"
for cloud in azure gcp; do
  if [[ $cloud == azure ]]; then ip=$azure_ip; port=16443; else ip=$gcp_ip; port=26443; fi
  ssh -S "$session/$cloud.sock" "experiment@$ip" bash -s < "$demo/k3s.sh"
  ssh -S "$session/$cloud.sock" "experiment@$ip" sudo cat /etc/rancher/k3s/k3s.yaml |
    sed "s|:6443|:$port|g; s|: default$|: demo-$cloud|g" > "$session/$cloud-kcfg"
done
KUBECONFIG="$session/azure-kcfg:$session/gcp-kcfg" kubectl config view --merge --flatten --raw > "$session/kubeconfig"
export KUBECONFIG="$session/kubeconfig"
kubectl config get-contexts
"$demo/configure" "$session" "$gcp_private"
ssh -S "$session/gcp.sock" "experiment@$gcp_ip" 'sudo k3s ctr images import -' < "$session/trial-image.tar"
```

`k3s.sh` checks each worker for `/dev/kvm`. The tested Azure worker also booted a standalone Firecracker guest. The GCP E2 worker lacked `/dev/kvm`. This demo explicitly selects the Kubernetes container profile. A full Fast Sandbox preset would need its own node, storage, template and guest-boot check on every targeted environment. The current demo installer takes an explicit profile and never falls back to another runtime.

Use the installer to preview the exact Helm commands, then apply the same commands with the same values. The base chart creates the upstream system namespace before the runtime Secrets are created. The demo's Kubernetes 1.36 admission policy adjusts only the CPU **request** of the OpenSandbox application container from one core to 250m. The one-core limit stays in effect. This gives the two-vCPU trial worker room for a second sandbox while preserving the existing one during the placement switch. Use dedicated trial clusters for this profile.

```bash
charts="$session/upstream/manifests/charts"
python_image=docker.io/library/python:3.12-alpine@sha256:c5ba3deef00c7758561a0f03c26f44f10589263d40e732b8748e0d1f38f6dd89
for cloud in azure gcp; do
  ctx="demo-$cloud"
  "$demo/install" plan runtime "$ctx" "$charts" "$session/$cloud-values"
  helm upgrade --install base "$charts/base" --kube-context "$ctx" -n default --wait
  kubectl --context "$ctx" create namespace opensandbox --dry-run=client -o yaml | kubectl --context "$ctx" apply -f -
  kubectl --context "$ctx" -n opensandbox-system create secret generic demo-runtime \
    --from-file="api-key=$session/$cloud-key"
  kubectl --context "$ctx" -n opensandbox-system create secret generic demo-gateway \
    --from-file="keys=$session/$cloud-ring" --from-file="active-key=$session/$cloud-active"
  "$demo/install" apply runtime "$ctx" "$charts" "$session/$cloud-values"
  "$demo/fixtures" "$ctx" "$session/fixture.crt" "$session/fixture.key" "$python_image"
done
kubectl --context demo-gcp create namespace differently
kubectl --context demo-gcp -n differently create secret generic demo-operator --from-file="bootstrap-token=$session/operator"
kubectl --context demo-gcp -n differently create secret generic demo-sealing --from-file="secrets-key=$session/sealing"
kubectl --context demo-gcp -n differently create secret generic demo-pools --from-file="gcp=$session/gcp-key" --from-file="azure=$session/azure-key"
kubectl --context demo-gcp apply -f "$session/bridge.yaml"
chart="$session/differently-0.1.0-demo.c872150.tgz"
"$demo/install" plan control demo-gcp "$chart" "$session" "$session/bridge-values.yaml"
"$demo/install" apply control demo-gcp "$chart" "$session" "$session/bridge-values.yaml"
```

The chart defaults used here keep the API and the gateways behind ClusterIP Services. Open the forwards in a terminal that will stay open. The Azure runtime forward also serves the SSH reverse connection from GCP, whose destination is a service backed by the GCP node's private address.

```bash
kubectl --context demo-azure -n opensandbox-system port-forward svc/opensandbox-server 18090:80 &
kubectl --context demo-azure -n opensandbox-system port-forward svc/opensandbox-ingress-gateway 18182:80 &
kubectl --context demo-gcp -n opensandbox-system port-forward svc/opensandbox-server 18092:80 &
kubectl --context demo-gcp -n opensandbox-system port-forward svc/opensandbox-ingress-gateway 18183:80 &
kubectl --context demo-gcp -n differently port-forward svc/differently-server 18080:8080 &
wait
```

Use a second terminal with the matching environment for the presenter steps. From this terminal, record the installation ID in the cloud ownership metadata once pool health is ready.

```bash
export PATH="$session/bin:$PATH"
export DIFFERENTLY_URL=http://127.0.0.1:18080
export DIFFERENTLY_API_KEY="$(cat "$session/operator")"
differently console -o json
id=$(differently console -o json | jq -er 'select(.authenticated) | .installation')
group_id=$(az group show --subscription "$subscription" --name "$trial" --query id -o tsv)
az tag update --resource-id "$group_id" --operation Merge --tags "differently-installation=$id"
gcloud compute instances add-labels "$trial" --project="$project" --zone=us-central1-a --labels="differently-installation=$id" --quiet
gcloud compute disks add-labels "$trial" --project="$project" --zone=us-central1-a \
  --labels="managed-by=differently,differently-installation=$id,purpose=dual-demo" --quiet
```

Use the [presenter script](#presenter-script) for the browser demo, or follow
the [GitHub Actions runbook](actions.md) for two live dispatches. For the
Actions demo, start with both pools healthy and accepting work.

## Run the project-scoped client

For the versioned public client workflow, use `"$demo/build" "$session" project-client` in **Build and provision**. It selects the tested `0.1.0-client.958cdbe` runtime. Follow the same provisioning and private forwarding steps. Replace the two earlier control-plane `install` commands with the commands below. The chart path and image tag come from the new session's build.

From this checkout, generate the values for the portable template and both pools.

```bash
go run ./cmd/differently setup helm-values examples/project-client/pools.example.yaml \
  > "$session/project-client-values.yaml"
chart=$(cat "$session/chart-path")
"$demo/install" plan control demo-gcp "$chart" "$session" "$session/bridge-values.yaml" \
  "$session/image-values.yaml" "$session/project-client-values.yaml"
"$demo/install" apply control demo-gcp "$chart" "$session" "$session/bridge-values.yaml" \
  "$session/image-values.yaml" "$session/project-client-values.yaml"
```

Run `differently console` with the operator credential to confirm both pools are healthy and accepting new work. Issue a short-lived project credential for the sample, use it in a separate terminal, and revoke it after the sample finishes. [Application guide](../../../docs/guides/project-client.md) · [Sample and fixture commands](../../../examples/project-client/README.md)

## Teardown

After the sandbox verification and cleanup, stop the local port-forwards, close the SSH control sessions, then remove the dedicated cloud resources:

```bash
ssh -S "$session/azure.sock" -O exit "experiment@$azure_ip"
ssh -S "$session/gcp.sock" -O exit "experiment@$gcp_ip"
"$demo/teardown" "$subscription" "$project" "$trial"
```

The teardown command checks the trial scope, deletes the Azure group, GCP VM and boot disk, firewall, subnet and network, and queries both providers for absence. The GCP VM also has a four-hour deletion backstop. All browser links become unusable when the demo is cleaned up.
