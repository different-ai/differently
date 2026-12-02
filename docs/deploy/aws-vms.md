# AWS EC2 VMs with Fast Sandbox microVMs

The [Azure VMs layout](azure-vms.md) on EC2: two instances with k3s,
OpenSandbox with both its Kubernetes runtime (containers) and Fast Sandbox
(Firecracker microVMs), Differently in front, and managed AWS services
around it. No EKS. Use it to run that layout on AWS, or as the target when
moving an installation from Azure or Google Cloud to AWS
([move an installation to another cloud](day-2.md#move-an-installation-to-another-cloud)).
For EKS, see [aws.md](aws.md).

> **Status: documented, not run.** Nothing on this page has been run on
> AWS. Every step mirrors one that ran on Azure on 2026-10-29
> ([azure-vms.md](azure-vms.md#verify)), the way [gcp-vms.md](gcp-vms.md)
> does for Google Cloud. The `aws` commands were written from AWS's
> documentation and the AWS CLI v2 command reference in December 2026. They
> were not executed, and their flags were not checked against a local
> `aws --help`. Items marked **unverified** are the ones most likely to need
> a fix on a first run.

| Piece | Azure (verified) | AWS (this page) |
|---|---|---|
| Control node | `Standard_D8s_v6` (8 vCPU, 32 GiB) | `m8i.2xlarge` (8 vCPU, 32 GiB) |
| KVM node | `Standard_D16s_v6` (16 vCPU, 64 GiB), nested KVM | `m8i.4xlarge` (16 vCPU, 64 GiB), `--cpu-options NestedVirtualization=enabled` |
| Fast Sandbox state root | 256 GiB Premium SSD P15, XFS with reflink | 256 GiB gp3 EBS with provisioned throughput, XFS with reflink |
| Database | PostgreSQL Flexible Server, private access | RDS for PostgreSQL in two private subnets |
| Snapshot registry | Azure Container Registry, repository-scoped token | ECR: a create-on-push template for `opensandbox-snapshots/`, an `images/` namespace, an IAM policy scoped to each, on the control node's instance role |
| Secrets | Key Vault through the Secrets Store CSI driver, the node's managed identity | Secrets Manager, synced into a Secret with the control node's instance role; or the CSI driver with AWS's provider, which needs IRSA |
| Ingress | Caddy on each node, Let's Encrypt, two host names | The same, on two Elastic IPs |
| Metadata endpoint to block | `169.254.169.254` and the wire server `168.63.129.16` | IMDS `169.254.169.254` (and `fd00:ec2::254` over IPv6); IMDSv2 required with hop limit 1 |

Nothing in Differently's code or chart is specific to any cloud. The
differences are in the infrastructure and in OpenSandbox's registry settings.

Throughout, `<account-id>`, `<region>` and `<zone>` are yours, for example
`us-east-1` and `us-east-1a`. Keep both instances and the database in one
region, and both instances in one Availability Zone.

## 1. Account, quota and region

```sh
aws configure set region <region>
aws sts get-caller-identity
aws ec2 describe-instance-type-offerings --location-type availability-zone \
  --filters Name=instance-type,Values=m8i.2xlarge,m8i.4xlarge Name=location,Values=<zone>
```

- **Nested virtualization** is an opt-in CPU option, set at launch with
  `--cpu-options NestedVirtualization=enabled` (or on a stopped instance with
  `aws ec2 modify-instance-cpu-options`). AWS documents it for virtual
  8th-gen Intel families such as C8i, M8i and R8i (KVM and Hyper-V as guest
  hypervisors), and lists more, including C7i, M7i and R7i; check
  [AWS's list](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/amazon-ec2-nested-virtualization.html)
  for your region. It costs nothing extra. It needs an AWS CLI recent enough
  to know the option (2026). That the option reaches the instance and exposes
  `/dev/kvm` to Ubuntu 24.04 is **unverified**: step 3 checks it first.
- **Bare metal** is the alternative: a `.metal` instance exposes KVM with no
  CPU option and is Firecracker's tested platform. The smallest Intel sizes
  are far larger than this layout's KVM node (`m7i.metal-24xl` has 96 vCPUs
  and 384 GiB), and a metal instance boots more slowly. Nothing else on this
  page changes. Firecracker documents nested virtualization as a development
  setup. The verified Azure layout runs nested KVM too, so this is the same
  situation, not a new one.
- **Quota.** This layout needs 24 vCPUs of standard On-Demand instances in
  the region (a `.metal` KVM node needs far more). New accounts often allow
  fewer. Check the quota, and request an increase before you start:

  ```sh
  aws service-quotas get-service-quota --service-code ec2 --quota-code L-1216C47A
  aws service-quotas request-service-quota-increase --service-code ec2 \
    --quota-code L-1216C47A --desired-value 32
  ```

- **Organization policy.** A service control policy can deny instance types
  or the CPU option. Ask for an exception for the account if one does.

## 2. Network, addresses and security groups

```sh
VPC=$(aws ec2 create-vpc --cidr-block 10.20.0.0/16 \
  --tag-specifications 'ResourceType=vpc,Tags=[{Key=Name,Value=differently},{Key=managed-by,Value=differently},{Key=differently-installation,Value=differently}]' \
  --query Vpc.VpcId --output text)

# The nodes' public subnet, and two private subnets for RDS (it needs two zones).
NODES=$(aws ec2 create-subnet --vpc-id "$VPC" --cidr-block 10.20.0.0/24 \
  --availability-zone <zone> --query Subnet.SubnetId --output text)
DB_A=$(aws ec2 create-subnet --vpc-id "$VPC" --cidr-block 10.20.16.0/24 \
  --availability-zone <zone> --query Subnet.SubnetId --output text)
DB_B=$(aws ec2 create-subnet --vpc-id "$VPC" --cidr-block 10.20.17.0/24 \
  --availability-zone <another zone> --query Subnet.SubnetId --output text)

# Internet access for the nodes' subnet only. The database subnets keep the
# VPC's main route table, which has no route out.
IGW=$(aws ec2 create-internet-gateway --query InternetGateway.InternetGatewayId --output text)
aws ec2 attach-internet-gateway --internet-gateway-id "$IGW" --vpc-id "$VPC"
RT=$(aws ec2 create-route-table --vpc-id "$VPC" --query RouteTable.RouteTableId --output text)
aws ec2 create-route --route-table-id "$RT" --destination-cidr-block 0.0.0.0/0 --gateway-id "$IGW"
aws ec2 associate-route-table --route-table-id "$RT" --subnet-id "$NODES"

# Two public IPs: sandbox content must not share an origin with the API.
for name in dly-api dly-sandbox; do
  aws ec2 allocate-address --domain vpc \
    --tag-specifications "ResourceType=elastic-ip,Tags=[{Key=Name,Value=$name},{Key=managed-by,Value=differently},{Key=differently-installation,Value=differently}]" \
    --query '[AllocationId,PublicIp]' --output text
done

SG=$(aws ec2 create-security-group --group-name dly-nodes \
  --description "Differently nodes" --vpc-id "$VPC" --query GroupId --output text)
aws ec2 authorize-security-group-ingress --group-id "$SG" --protocol tcp --port 443 --cidr 0.0.0.0/0
aws ec2 authorize-security-group-ingress --group-id "$SG" --protocol tcp --port 80 --cidr 0.0.0.0/0
aws ec2 authorize-security-group-ingress --group-id "$SG" --protocol tcp --port 22 --cidr <operator CIDR>
aws ec2 authorize-security-group-ingress --group-id "$SG" --protocol -1 --source-group "$SG"

SG_DB=$(aws ec2 create-security-group --group-name dly-db \
  --description "Differently database" --vpc-id "$VPC" --query GroupId --output text)
aws ec2 authorize-security-group-ingress --group-id "$SG_DB" --protocol tcp --port 5432 --source-group "$SG"
```

- 443 is public for the same reason as on Azure: people's browsers open port
  URLs, and clients call the API. Every API call still needs a key.
- SSH is allowed from operators' addresses only, as on Azure. To keep port
  22 off the internet entirely, use an EC2 Instance Connect Endpoint in the
  nodes' subnet instead (`aws ec2 create-instance-connect-endpoint`, then
  `aws ec2-instance-connect ssh --connection-type eice`), and allow 22 only
  from the endpoint's security group. Session Manager is not used here,
  because it needs an instance role on the KVM node.
- The self-referencing rule lets the two nodes reach each other (k3s API
  6443, flannel VXLAN 8472/udp, kubelet 10250, the KVM node's private
  registry). Pod traffic between nodes travels inside VXLAN on node
  addresses, so EC2's source/destination check can stay on.
- The whole VPC, including the database subnets and the VPC's DNS resolver
  (`10.20.0.2`), sits inside `10.0.0.0/8`, so the sandbox NetworkPolicies of
  step 9 already exclude it.
- Point two DNS names at the two addresses: the API host at `dly-api`, the
  sandbox host at `dly-sandbox`. Use names in a domain you control, so a
  later move is a DNS change rather than a client change.

## 3. Instances

Give the control node its own role, through an instance profile, with access
to its secrets and the snapshot registry and nothing else (the policy below).
The KVM node gets no instance profile at all: nothing on it needs AWS APIs,
and a sandbox that escaped to the host would find no credentials in the
instance metadata service.

```sh
cat > dly-ec2-trust.json <<'EOF'
{"Version": "2012-10-17", "Statement": [{"Effect": "Allow",
  "Principal": {"Service": "ec2.amazonaws.com"}, "Action": "sts:AssumeRole"}]}
EOF
cat > dly-control-policy.json <<'EOF'
{"Version": "2012-10-17", "Statement": [
  {"Sid": "Secrets", "Effect": "Allow",
   "Action": ["secretsmanager:GetSecretValue", "secretsmanager:DescribeSecret"],
   "Resource": "arn:aws:secretsmanager:<region>:<account-id>:secret:differently/*"},
  {"Sid": "RegistryLogin", "Effect": "Allow",
   "Action": "ecr:GetAuthorizationToken", "Resource": "*"},
  {"Sid": "Snapshots", "Effect": "Allow",
   "Action": ["ecr:CreateRepository", "ecr:BatchCheckLayerAvailability",
              "ecr:GetDownloadUrlForLayer", "ecr:BatchGetImage",
              "ecr:InitiateLayerUpload", "ecr:UploadLayerPart",
              "ecr:CompleteLayerUpload", "ecr:PutImage",
              "ecr:DescribeImages", "ecr:ListImages", "ecr:BatchDeleteImage"],
   "Resource": "arn:aws:ecr:<region>:<account-id>:repository/opensandbox-snapshots/*"},
  {"Sid": "Images", "Effect": "Allow",
   "Action": ["ecr:BatchCheckLayerAvailability", "ecr:GetDownloadUrlForLayer",
              "ecr:BatchGetImage", "ecr:DescribeImages", "ecr:ListImages"],
   "Resource": "arn:aws:ecr:<region>:<account-id>:repository/images/*"}]}
EOF

aws iam create-role --role-name dly-control --assume-role-policy-document file://dly-ec2-trust.json \
  --tags Key=managed-by,Value=differently Key=differently-installation,Value=differently
aws iam put-role-policy --role-name dly-control --policy-name differently \
  --policy-document file://dly-control-policy.json
aws iam create-instance-profile --instance-profile-name dly-control
aws iam add-role-to-instance-profile --instance-profile-name dly-control --role-name dly-control

aws ec2 import-key-pair --key-name dly --public-key-material fileb://~/.ssh/id_ed25519.pub
```

A new instance profile can take a few seconds to become usable by
`run-instances`; retry if it reports an invalid profile name.

```sh
UBUNTU=resolve:ssm:/aws/service/canonical/ubuntu/server/24.04/stable/current/amd64/hvm/ebs-gp3/ami-id
TAGS='{Key=managed-by,Value=differently},{Key=differently-installation,Value=differently}'

CONTROL=$(aws ec2 run-instances --image-id "$UBUNTU" --instance-type m8i.2xlarge \
  --subnet-id "$NODES" --private-ip-address 10.20.0.10 --security-group-ids "$SG" \
  --key-name dly --iam-instance-profile Name=dly-control \
  --metadata-options HttpEndpoint=enabled,HttpTokens=required,HttpPutResponseHopLimit=1,HttpProtocolIpv6=disabled \
  --block-device-mappings '[{"DeviceName":"/dev/sda1","Ebs":{"VolumeSize":128,"VolumeType":"gp3","Encrypted":true}}]' \
  --tag-specifications "ResourceType=instance,Tags=[{Key=Name,Value=dly-control},$TAGS]" \
                       "ResourceType=volume,Tags=[$TAGS]" \
  --query 'Instances[0].InstanceId' --output text)

KVM=$(aws ec2 run-instances --image-id "$UBUNTU" --instance-type m8i.4xlarge \
  --cpu-options NestedVirtualization=enabled \
  --subnet-id "$NODES" --private-ip-address 10.20.0.11 --security-group-ids "$SG" \
  --key-name dly \
  --metadata-options HttpEndpoint=enabled,HttpTokens=required,HttpPutResponseHopLimit=1,HttpProtocolIpv6=disabled \
  --block-device-mappings '[{"DeviceName":"/dev/sda1","Ebs":{"VolumeSize":128,"VolumeType":"gp3","Encrypted":true}},
    {"DeviceName":"/dev/sdf","Ebs":{"VolumeSize":256,"VolumeType":"gp3","Iops":3000,"Throughput":500,"Encrypted":true,"DeleteOnTermination":false}}]' \
  --tag-specifications "ResourceType=instance,Tags=[{Key=Name,Value=dly-kvm},$TAGS]" \
                       "ResourceType=volume,Tags=[$TAGS]" \
  --query 'Instances[0].InstanceId' --output text)

aws ec2 wait instance-running --instance-ids "$CONTROL" "$KVM"
aws ec2 associate-address --instance-id "$CONTROL" --allocation-id <dly-api allocation ID>
aws ec2 associate-address --instance-id "$KVM" --allocation-id <dly-sandbox allocation ID>
```

- **IMDSv2 required, hop limit 1.** A pod on the k3s pod network is one
  routed hop from the host, so with hop limit 1 its token request never comes
  back and it cannot reach the control node's role; only host processes and
  host-network pods can. That is the first of two controls; the
  NetworkPolicies of step 9 are the second. `HttpProtocolIpv6=disabled` (the
  default) keeps the IPv6 endpoint `fd00:ec2::254` off. The KVM node keeps
  the metadata service enabled because Ubuntu's cloud-init reads the SSH key
  from it; it holds no credentials there.
- The subnet gives no public IP at launch, so the instances reach the
  internet only once their Elastic IPs are associated.
- The Ubuntu image comes from Canonical's public SSM parameter. Ubuntu's root
  device is `/dev/sda1`.
- **Pause time is disk throughput.** Every Fast Sandbox pause writes, reads
  back and uploads the whole checkpoint (14 GB for a Workbot desktop) through
  the state-root disk. On Azure that disk served about 175 MB/s and a pause
  took 174–186 s
  ([measurements](../research/fast-sandbox-pause-time.md)). gp3 lets you
  provision throughput separately from size, at up to 0.25 MiB/s per
  provisioned IOPS, so 500 MiB/s fits within the baseline 3,000 IOPS. The
  instance's own EBS bandwidth caps it as well; check its baseline, not its
  burst:
  `aws ec2 describe-instance-types --instance-types m8i.4xlarge --query 'InstanceTypes[0].EbsInfo.EbsOptimizedInfo'`.
  That pauses get shorter in proportion is an **estimate**, not a
  measurement.
- `DeleteOnTermination: false` keeps the state-root volume, with its
  templates and artifact store, if the instance is terminated.

On the KVM node, check KVM and prepare the state root. EC2 presents EBS
volumes as NVMe devices named after the volume ID:

```sh
aws ec2 describe-volumes --filters Name=attachment.instance-id,Values="$KVM" \
  Name=attachment.device,Values=/dev/sdf --query 'Volumes[0].VolumeId' --output text
ssh ubuntu@<dly-sandbox address>
ls -l /dev/kvm && grep -c vmx /proc/cpuinfo          # the device exists; VT-x is exposed
DEV=/dev/disk/by-id/nvme-Amazon_Elastic_Block_Store_vol<volume ID without "vol-">
sudo mkfs.xfs -m reflink=1 "$DEV"
sudo mkdir -p /var/lib/fast-sandbox
echo "UUID=$(sudo blkid -s UUID -o value "$DEV") /var/lib/fast-sandbox xfs defaults,nofail 0 2" | sudo tee -a /etc/fstab
sudo mount /var/lib/fast-sandbox
```

If `/dev/kvm` is missing, the CPU option did not reach the instance:
`aws ec2 describe-instances --instance-ids "$KVM" --query 'Reservations[0].Instances[0].CpuOptions'`
shows what it got. Stop it, set the option with
`aws ec2 modify-instance-cpu-options`, and start it again, or use a `.metal`
type.

Check the rest of Fast Sandbox's host requirements there (kernel, cgroup v2,
`/dev/net/tun`, `/dev/shm` size):
[prerequisites.md](prerequisites.md#kvm-hosts-fast-sandbox-only).

## 4. Database

```sh
aws rds create-db-subnet-group --db-subnet-group-name differently \
  --db-subnet-group-description "Differently database" --subnet-ids "$DB_A" "$DB_B"
aws rds create-db-instance --db-instance-identifier differently-pg \
  --engine postgres --engine-version 17 --db-instance-class db.m7g.large \
  --allocated-storage 64 --storage-type gp3 --storage-encrypted \
  --db-name differently --master-username differently --master-user-password '<password>' \
  --db-subnet-group-name differently --vpc-security-group-ids "$SG_DB" \
  --no-publicly-accessible --no-multi-az \
  --backup-retention-period 7 --preferred-backup-window 03:00-03:30 \
  --deletion-protection \
  --tags Key=managed-by,Value=differently Key=differently-installation,Value=differently
aws rds wait db-instance-available --db-instance-identifier differently-pg
aws rds describe-db-instances --db-instance-identifier differently-pg \
  --query 'DBInstances[0].Endpoint.Address' --output text
```

- When moving an installation, use the same major version as the source
  database (`SHOW server_version;` there). Differently's migrations need no
  extension and no superuser.
- `--multi-az` adds a standby in another zone. The Azure layout's database
  was not highly available either. A backup retention above zero turns on
  point-in-time recovery.
- The database URL is
  `postgres://differently:<password>@<endpoint>:5432/differently?sslmode=require`.
  The endpoint is a name that resolves to an address in the database
  subnets from inside the VPC. RDS for PostgreSQL 15 and later refuses
  connections without TLS by default (`rds.force_ssl`). For `verify-full`,
  mount the region's CA bundle
  (`https://truststore.pki.rds.amazonaws.com/<region>/<region>-bundle.pem`,
  [certificates](day-2.md#certificates)).

## 5. k3s and registry access

Install k3s with `--disable traefik --disable servicelb` on the control node
and join the KVM node as an agent over the private network
(`K3S_URL=https://10.20.0.10:6443`). Label the nodes as on Azure
(`differently.dev/role=control`, `sandbox-runtime=fast-sandbox`).

In ECR every image name is its own repository, and a push to a repository
that does not exist fails. The image committer pushes each sandbox's
snapshot to its own image under `opensandbox-snapshots/` (the reason Azure
needed a wildcard scope), so let ECR create those repositories on push with a
[repository creation template](https://docs.aws.amazon.com/AmazonECR/latest/userguide/repository-creation-templates.html):

```sh
aws ecr create-repository-creation-template --prefix opensandbox-snapshots \
  --applied-for CREATE_ON_PUSH --image-tag-mutability MUTABLE \
  --encryption-configuration encryptionType=AES256
aws ecr create-repository --repository-name images/<template image> \
  --encryption-configuration encryptionType=AES256 \
  --tags Key=managed-by,Value=differently Key=differently-installation,Value=differently
```

- Create on push is from December 2025. The template sets no tags, because
  tags in a template need a repository creation role. Whether the pushing
  principal needs `ecr:CreateRepository` (granted in step 3) or the template
  alone suffices is **unverified**; so is OpenSandbox's committer working
  against create on push at all. If it fails, create each snapshot
  repository ahead of time, which OpenSandbox does not do for you.
- The policy in step 3 is the counterpart of Azure's scope map: read, write,
  create and delete on `opensandbox-snapshots/*`, read only on `images/*`.
  A lifecycle policy in the template can expire old snapshots; Differently
  does not delete them.

There is no static password for ECR: a registry login is a token from
`aws ecr get-login-password`, valid for 12 hours. The control node refreshes
it into the docker-registry Secret that OpenSandbox's controller uses to push
and pull snapshots (`ecr-snapshots`, in the `opensandbox` namespace), with
its instance role, from the host: see the sync script in step 7. Kubelet
pulls the snapshots back with the same Secret (`resumePullSecret`), so the
nodes need no registry credentials of their own. Whether the controller picks
up the replaced Secret without a restart is **unverified**; with tokens that
expire, this is the riskiest piece of the page. For node-level pulls from
`images/`, k3s accepts a kubelet image credential provider
(`--image-credential-provider-bin-dir`, `--image-credential-provider-config`)
with the ECR provider from `kubernetes/cloud-provider-aws` (**unverified**
here).

## 6. OpenSandbox and Fast Sandbox

Exactly as in [azure-vms.md, steps 3 and 4](azure-vms.md#3-opensandbox-kubernetes-runtime),
with these substitutions:

- controller: `snapshot.registry: <account-id>.dkr.ecr.<region>.amazonaws.com/opensandbox-snapshots`,
  and `snapshotPushSecret` and `resumePullSecret` naming `ecr-snapshots`;
- `gateway.host` for both servers is the sandbox host name of step 2;
- the template builder's anonymous source registry (`registry:2`) binds to
  the KVM node's private address `10.20.0.11`, which no security group rule
  exposes. Copy template images into it from `images/`, using the `stage`
  containerd namespace as on Azure, because k3s discards layers it has
  unpacked. The KVM node has no role, so pass a token from a machine that
  has one: `k3s ctr -n stage images pull --user AWS:<aws ecr get-login-password> ...`;
- the Garage artifact store, the guest kernel with nftables, the idle
  sweeper, the template store on a volume, the warm SandboxPool and the
  one-desktop-template-per-node rule carry over unchanged. On `m8i.4xlarge`
  the same three fastlets of two 2 vCPU / 4 GiB sandboxes fit as on
  `Standard_D16s_v6`: both have 16 vCPUs and 64 GiB.

## 7. Secrets Manager

Store each value without a trailing newline. Write each one to a file with
`printf '%s'` in a directory only you can read, then:

```sh
for name in database-url bootstrap-token secrets-key osb-api-key osb-fsb-api-key; do
  aws secretsmanager create-secret --name "differently/$name" \
    --secret-string "file://secrets/$name" \
    --tags Key=managed-by,Value=differently Key=differently-installation,Value=differently
done
shred -u secrets/*
aws secretsmanager list-secret-version-ids --secret-id differently/secrets-key
```

The local console's **Cloud secrets** can publish the same values to Secrets
Manager instead ([cloud environments](../guides/cloud-environments.md)).
When moving an installation, `differently/secrets-key` and
`differently/bootstrap-token` must hold the old installation's exact values:
without the same secrets key, the provider credentials stored in the database
cannot be opened ([what moves](day-2.md#what-moves-and-what-does-not)).

AWS's provider for the Secrets Store CSI driver (ASCP,
[`aws/secrets-store-csi-driver-provider-aws`](https://github.com/aws/secrets-store-csi-driver-provider-aws))
authenticates only with IAM roles for service accounts (IRSA) or EKS Pod
Identity, which exists only on EKS. Its documentation describes no mode that
uses the node's instance profile, the counterpart of Azure's
`useVMManagedIdentity` and Google's `auth: provider-adc`. So this page offers
two ways; the first is recommended.

**With the control node's instance profile.** A script on the control node's
host, which can reach the instance role, writes the `differently-kv` Secret
and the registry Secret of step 5. Install the AWS CLI there
(`sudo snap install aws-cli --classic`), then save as
`/usr/local/sbin/dly-sync` (mode 0700):

```bash
#!/bin/bash
set -euo pipefail
export KUBECONFIG=/etc/rancher/k3s/k3s.yaml AWS_DEFAULT_REGION=<region>
d=$(mktemp -d); trap 'rm -rf "$d"' EXIT                 # mode 0700
get() {   # $1: secret, $2: file name, then any extra arguments
  local v   # assigned on its own line, so a failed call stops the script
  v=$(aws secretsmanager get-secret-value --secret-id "differently/$1" \
    --query SecretString --output text "${@:3}")
  printf '%s' "$v" > "$d/$2"
}
get database-url database-url
get bootstrap-token bootstrap-token
get secrets-key secrets-key --version-id <pinned version ID>
get osb-api-key api-key
get osb-fsb-api-key osb-fsb-api-key
kubectl -n differently create secret generic differently-kv --from-file="$d" \
  --dry-run=client -o yaml | kubectl apply -f -

token=$(aws ecr get-login-password)
kubectl -n opensandbox create secret docker-registry ecr-snapshots \
  --docker-server=<account-id>.dkr.ecr.<region>.amazonaws.com --docker-username=AWS \
  --docker-password="$token" \
  --dry-run=client -o yaml | kubectl apply -f -
```

Run it once by hand, then every five minutes:
`echo '*/5 * * * * root /usr/local/sbin/dly-sync' | sudo tee /etc/cron.d/dly-sync`.

- The Secret exists before the chart is installed, so the pre-install
  migration Job finds it, and no `pause` Deployment is needed.
- **Pin the secrets key's version** (`--version-id` above, from
  `list-secret-version-ids`), as you pin `objectVersion` on Key Vault. A new
  version reaching the server at its next restart makes every stored
  credential unreadable
  ([back up the secrets key](../guides/keys-and-providers.md#back-up-the-secrets-key)).
- The trade-off is Azure's: no per-namespace identity, and anyone with root
  on the control node can read the secrets. The script as written is
  **unverified**.

**With the CSI driver and ASCP (IRSA).** For parity with the Azure and
Google Cloud pages, at the cost of an OIDC issuer: publish k3s's service
account issuer discovery document and keys at a public HTTPS URL (start the
server with `--kube-apiserver-arg=service-account-issuer=<URL>` and
`--kube-apiserver-arg=service-account-jwks-uri=<URL>/openid/v1/jwks`),
register it with `aws iam create-open-id-connect-provider` for the audience
`sts.amazonaws.com`, give a role that trusts it for the service accounts
that mount the volume the Secrets statement of step 3, annotate those
service accounts with `eks.amazonaws.com/role-arn`, and set the CSI driver's `tokenRequests` to
that audience. Install the driver with Secret syncing
(`helm install csi-secrets-store secrets-store-csi-driver/secrets-store-csi-driver -n kube-system --set syncSecret.enabled=true`
from `https://kubernetes-sigs.github.io/secrets-store-csi-driver/charts`)
and the provider (chart `secrets-store-csi-driver-provider-aws` from
`https://aws.github.io/secrets-store-csi-driver-provider-aws`), then:

```yaml
apiVersion: secrets-store.csi.x-k8s.io/v1
kind: SecretProviderClass
metadata: {name: differently-kv, namespace: differently}
spec:
  provider: aws
  parameters:
    region: <region>
    objects: |
      - {objectName: differently/database-url, objectType: secretsmanager, objectAlias: database-url}
      - {objectName: differently/bootstrap-token, objectType: secretsmanager, objectAlias: bootstrap-token}
      - {objectName: differently/secrets-key, objectType: secretsmanager, objectAlias: secrets-key, objectVersion: <pinned version ID>}
      - {objectName: differently/osb-api-key, objectType: secretsmanager, objectAlias: api-key}
      - {objectName: differently/osb-fsb-api-key, objectType: secretsmanager, objectAlias: osb-fsb-api-key}
  secretObjects:
    - secretName: differently-kv
      type: Opaque
      data:
        - {objectName: database-url, key: database-url}
        - {objectName: bootstrap-token, key: bootstrap-token}
        - {objectName: secrets-key, key: secrets-key}
        - {objectName: api-key, key: api-key}
```

As on Azure, the driver syncs `differently-kv` only while a pod mounts the
volume, so run the same small `pause` Deployment. This whole path is
**unverified** on k3s. The registry Secret still comes from the host script.

Sandboxes must not reach the instance metadata service, or a container on
the control node could read these secrets through the node's role. The hop
limit of step 3 and the NetworkPolicies of step 9 cover that.

## 8. Differently

The values are those of [azure-vms.md, step 6](azure-vms.md#6-differently),
with the AWS addresses:

```yaml
postgresql:
  external: {existingSecret: differently-kv}
auth:
  existingSecret: differently-kv
secrets:
  existingSecret: differently-kv
opensandbox:
  existingSecret: differently-kv
networkPolicy:
  server:
    egress:
      databaseCIDRs: [10.20.16.0/23]         # the two database subnets
      extra:                                 # Fast Sandbox execd through the public sandbox host
        - to: [{ipBlock: {cidr: <dly-sandbox address>/32}}]
          ports: [{port: 443, protocol: TCP}]
```

Mount `differently-kv` at `/mnt/kv` in `server.extraVolumes` (a Secret
volume with the host script, the CSI volume with ASCP), and keep the
microVM pool's `credentials: {file: /mnt/kv/osb-fsb-api-key}`. Pools on
Freestyle and Daytona need nothing new: their keys are stored in Differently
(`secret:`) and move with the database.

For portable workspaces, `differently setup workspace-storage aws` can create
a private S3 bucket that the server reaches with its IAM role
([workspace storage](../guides/workspace-storage.md)). On this layout the
server's pods are on the pod network, so hop limit 1 keeps them from the
control node's role too. Either raise that node's hop limit to 2 and rely on
the NetworkPolicies of step 9 alone to keep container sandboxes (which share
the node) away from it, or give the server credentials another way.

## 9. Ingress and sandbox network policy

Caddy, as on Azure: a host-network Deployment on each node, Let's Encrypt
for both names, `flush_interval -1`. The API host goes to
`dly-differently-server:8080`. On the sandbox host, `/fsb/*` (prefix
stripped) goes to the Fast Sandbox gateway and everything else to the
Kubernetes runtime's gateway.

NetworkPolicies, enforced by k3s. They are Azure's without the wire server:

- namespace `opensandbox` (container sandboxes): egress to kube-dns and to
  `0.0.0.0/0` except `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`,
  `169.254.0.0/16` and `100.64.0.0/10`. `10.0.0.0/8` covers the VPC,
  including the database and the VPC resolver. `169.254.0.0/16` covers IMDS
  (`169.254.169.254`), the Amazon DNS resolver and Time Sync addresses, and
  the ECS and EKS Pod Identity agent addresses (`169.254.170.2`,
  `169.254.170.23`), which nothing on this layout runs;
- namespace `opensandbox-dataplane` (fastlets): no `169.254.0.0/16` or
  `10.20.0.0/16`;
- template build pods (label `sandbox.fast.io/sandboxtemplate`) also need
  the API server (`10.20.0.10:6443`) and the source registry
  (`10.20.0.11:5000`).

This layout is IPv4 only. If you add IPv6 to the VPC and run k3s dual-stack,
also exclude `fd00:ec2::/32` (IMDS at `fd00:ec2::254`, the Pod Identity agent
at `fd00:ec2::23`) from sandbox egress.

## Verify

None of these has run on AWS. They are the checks that passed on Azure
([azure-vms.md](azure-vms.md#verify)):

| Check | How |
|---|---|
| KVM on the node | `ls -l /dev/kvm`, `grep -c vmx /proc/cpuinfo` on `dly-kvm` |
| Metadata closed to pods | from a pod on the pod network: `curl -m 5 -X PUT http://169.254.169.254/latest/api/token -H 'X-aws-ec2-metadata-token-ttl-seconds: 60'` gets no token |
| Pools healthy | `curl -fsS -H "Authorization: Bearer $DIFFERENTLY_API_KEY" "$DIFFERENTLY_URL/v1/admin/pools" \| jq '.items[] \| {name, health: .health.status}'` |
| Container sandbox egress | from a sandbox: the metadata service, RDS, the Kubernetes API and Redis refused; the internet reachable |
| Container pool stop/start through ECR | a stop pushes a snapshot under `opensandbox-snapshots/` (created on push), and a start pulls it back with the disk kept; repeat after 12 hours, once the first registry token has expired |
| Fast Sandbox create, pause/resume and fork | as on Azure; record the pause time against the provisioned disk throughput |
| Adapter live scenario | `go test -tags live ./internal/adapters/opensandbox/` against the Fast Sandbox server |
| End-to-end suite on the microVM pool | `make e2e` with `DIFFERENTLY_E2E_POOL`, `DIFFERENTLY_E2E_TEMPLATE` and `DIFFERENTLY_E2E_METRICS_URL` set as on Azure |
| Audit chain | `curl -fsS -H "Authorization: Bearer $DIFFERENTLY_API_KEY" "$DIFFERENTLY_URL/v1/admin/audit/verify" \| jq .` |

Update this page's status, and the support matrix in
[README.md](README.md#support-matrix), with what ran and when.
