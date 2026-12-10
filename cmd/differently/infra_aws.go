package main

import (
	"fmt"
	"strings"

	"github.com/different-ai/differently/internal/tfrun"
)

// AWS targets are rendered as a Terraform configuration over the maintained
// terraform-aws-modules, applied with the OpenTofu or Terraform the person
// has installed (infra_terraform.go). An EKS cluster needs its network and
// roles first, so the configuration holds all of it: a VPC across two zones
// with public and private subnets and one NAT gateway, unless the target
// names an existing VPC (infra_network.go); the cluster with its
// roles, an OIDC provider and the Pod Identity agent; the VPC CNI with
// NetworkPolicy enforced; the EBS CSI driver with its StorageClass as the
// cluster's default, so volumes can be claimed; a
// role for the AWS Load Balancer Controller; and one managed node group of
// the file's size and count on the private subnets.

const (
	// infraAWSNodeGroup is the managed node group the configuration creates.
	infraAWSNodeGroup = "differently"
	infraAWSVPC       = "10.42.0.0/16"

	// The versions the configuration is validated against. The provider
	// constraint is the floor the modules need; the modules are exact.
	infraAWSProvider          = "~> 6.59"
	infraAWSVPCModule         = "6.9.0"
	infraAWSEKSModule         = "21.30.2"
	infraAWSPodIdentityModule = "2.12.0"
)

// renderEKS writes the target's Terraform configuration. Every value from
// the file is written as a quoted HCL string, which is never interpolated.
func renderEKS(f infraFile, t infraTarget) string {
	q := hclString
	b := &strings.Builder{}
	w := func(format string, args ...any) { fmt.Fprintf(b, format, args...) }
	b.WriteString(renderAWSHeader(f, t))
	vpcID, privateSubnets, _, network := renderAWSNetworkBlock(f, t)
	b.WriteString(network)
	w(`# The EBS CSI driver's role, taken through Pod Identity.
module "ebs_csi_identity" {
  source  = "terraform-aws-modules/eks-pod-identity/aws"
  version = %s

  name                      = "${local.name}-ebs-csi"
  attach_aws_ebs_csi_policy = true
}

# The role the AWS Load Balancer Controller takes once it is installed.
module "lb_controller_identity" {
  source  = "terraform-aws-modules/eks-pod-identity/aws"
  version = %s

  name                            = "${local.name}-lb-controller"
  attach_aws_lb_controller_policy = true

  associations = {
    this = {
      cluster_name    = module.eks.cluster_name
      namespace       = "kube-system"
      service_account = "aws-load-balancer-controller"
    }
  }
}

module "eks" {
  source  = "terraform-aws-modules/eks/aws"
  version = %s

  name = local.name

  endpoint_public_access = true

  # Whoever applies this administers the cluster, as the creator of a GKE or
  # AKS cluster does.
  enable_cluster_creator_admin_permissions = true
  authentication_mode                      = "API_AND_CONFIG_MAP"

  addons = {
    coredns    = {}
    kube-proxy = {}
    # The Pod Identity agent serves `+"`setup workspace-storage aws --identity pod-identity`"+`.
    eks-pod-identity-agent = { before_compute = true }
    # The VPC CNI enforces NetworkPolicy for sandbox egress, as GKE's
    # Dataplane V2 and AKS's Cilium do.
    vpc-cni = {
      before_compute       = true
      configuration_values = jsonencode({ enableNetworkPolicy = "true" })
    }
    # The driver's own StorageClass, ebs-csi-default-sc, is the cluster's
    # default: a new EKS cluster marks none, and a claim that names no class
    # (Differently's data volume, a stack's database) would never bind.
    aws-ebs-csi-driver = {
      configuration_values = jsonencode({ defaultStorageClass = { enabled = true } })
      pod_identity_association = [{
        role_arn        = module.ebs_csi_identity.iam_role_arn
        service_account = "ebs-csi-controller-sa"
      }]
    }
  }

  vpc_id     = %s
  subnet_ids = %s

  # A fixed size. The module leaves the running size alone after creation, so
  # `+"`differently cloud apply`"+` resizes the group before it applies a new count.
  eks_managed_node_groups = {
    %s = {
      ami_type       = "AL2023_x86_64_STANDARD"
      instance_types = [%s]
      min_size       = %d
      desired_size   = %d
      max_size       = %d
    }
  }
}

output "cluster_id" {
  value = module.eks.cluster_arn
}

output "connect" {
  description = "Connects kubectl to the cluster."
  value       = %s
}

output "cluster" {
  description = "The cluster's identity, for what is deployed onto it."
  value = {
    name              = module.eks.cluster_name
    arn               = module.eks.cluster_arn
    endpoint          = module.eks.cluster_endpoint
    oidc_provider_arn = module.eks.oidc_provider_arn
  }
}

output "network" {
  description = "The cluster's private network, for a database or cache that joins it."
  value = {
    vpc_id               = %s
    private_subnets      = %s
    node_security_groups = [module.eks.node_security_group_id, module.eks.cluster_primary_security_group_id]
  }
}

output %s {
  value = var.%s
}
`, q(infraAWSPodIdentityModule), q(infraAWSPodIdentityModule), q(infraAWSEKSModule), vpcID, privateSubnets,
		infraAWSNodeGroup, q(f.machineType(t)), f.Cluster.Nodes.Count, f.Cluster.Nodes.Count, f.Cluster.Nodes.Count,
		q(strings.Join(infraConnectCommand(installHost{}, f, t, f.infraContext(t)), " ")), vpcID, privateSubnets, q(tfrun.ToolVariable), tfrun.ToolVariable)
	return b.String()
}

// infraAWSResize sets a node group's size with the aws CLI. Terraform's
// module ignores the running size after creation, and EKS refuses a minimum
// above it, so the group is resized before a new count is applied.
func infraAWSResize(f infraFile, t infraTarget, group string) [][]string {
	n := fmt.Sprint(f.Cluster.Nodes.Count)
	return [][]string{
		awsArgs(t, "aws", "eks", "update-nodegroup-config", "--cluster-name", f.Cluster.Name, "--nodegroup-name", group,
			"--scaling-config", "minSize="+n+",maxSize="+n+",desiredSize="+n),
		awsArgs(t, "aws", "eks", "wait", "nodegroup-active", "--cluster-name", f.Cluster.Name, "--nodegroup-name", group),
	}
}

// renderAWSHeader opens an AWS target's configuration: the tool floor, the
// provider in the target's region and account, and the tool variable.
func renderAWSHeader(f infraFile, t infraTarget) string {
	q := hclString
	return fmt.Sprintf(`terraform {
  required_version = %s

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = %s
    }
  }

  # The state's bucket and key are in %s.
  backend "s3" {}
}

# The account is named, so a sign-in for another account creates nothing.
provider "aws" {
  region              = %s
  allowed_account_ids = [%s]

  default_tags {
    tags = {
      differently-installation = %s
      managed-by               = "differently"
    }
  }
}

variable %s {
  description = "The tool that owns this state: tofu or terraform."
  type        = string

  validation {
    condition     = contains(["tofu", "terraform"], var.%s)
    error_message = "Use tofu or terraform."
  }
}

`, q(">= "+tfrun.ToolFloor), q(infraAWSProvider), tfrun.BackendFile, q(t.Location), q(t.Account), q(f.Installation),
		q(tfrun.ToolVariable), tfrun.ToolVariable)
}

// renderAWSNetworkBlock is an AWS target's network: its own VPC across two
// zones with public and private subnets and one NAT gateway, or the IDs of
// an existing one. A target with a cluster and one without render the same
// VPC at the same address, so a cluster added later joins it unchanged. It
// returns the VPC, the private and the public subnets as HCL values.
func renderAWSNetworkBlock(f infraFile, t infraTarget) (vpcID, privateSubnets, publicSubnets, block string) {
	q := hclString
	if n := t.Network; n != nil {
		var private, public []string
		for _, id := range n.PrivateSubnets {
			private = append(private, q(id))
		}
		for _, id := range n.PublicSubnets {
			public = append(public, q(id))
		}
		what := "the cluster's own security groups and network interfaces"
		if t.clusterless {
			what = "nothing: the stacks' platform and needs add their own\n  # security groups and network interfaces"
		}
		return q(n.VPC), "local.private_subnets", "[" + strings.Join(public, ", ") + "]", fmt.Sprintf(`locals {
  name = %s

  # An existing VPC, named by its ID: this configuration creates nothing in
  # it but %s, and
  # never changes the VPC, its subnets, routes or tags.
  private_subnets = [%s]
}

`, q(f.Cluster.Name), what, strings.Join(private, ", "))
	}
	return "module.vpc.vpc_id", "module.vpc.private_subnets", "module.vpc.public_subnets", fmt.Sprintf(`data "aws_availability_zones" "available" {
  filter {
    name   = "opt-in-status"
    values = ["opt-in-not-required"]
  }
}

locals {
  name = %s
  azs  = slice(data.aws_availability_zones.available.names, 0, 2)
}

module "vpc" {
  source  = "terraform-aws-modules/vpc/aws"
  version = %s

  name = local.name
  cidr = %s
  azs  = local.azs

  private_subnets = ["10.42.0.0/20", "10.42.16.0/20"]
  public_subnets  = ["10.42.48.0/24", "10.42.49.0/24"]

  enable_nat_gateway = true
  single_nat_gateway = true

  public_subnet_tags  = { "kubernetes.io/role/elb" = 1 }
  private_subnet_tags = { "kubernetes.io/role/internal-elb" = 1 }
}

`, q(f.Cluster.Name), q(infraAWSVPCModule), q(infraAWSVPC))
}

// renderAWSTargetNetwork writes an AWS target without a cluster: its
// network alone, for ECS and the stacks' needs, with no EKS cluster, roles
// or nodes.
func renderAWSTargetNetwork(f infraFile, t infraTarget) string {
	q := hclString
	b := &strings.Builder{}
	b.WriteString(renderAWSHeader(f, t))
	b.WriteString("# A target without a cluster: its stacks run on Amazon ECS on AWS Fargate,\n# which their own configurations create in this network.\n\n")
	vpcID, privateSubnets, publicSubnets, network := renderAWSNetworkBlock(f, t)
	b.WriteString(network)
	fmt.Fprintf(b, `output "network" {
  description = "The target's network, for the stacks on ECS and their databases and caches."
  value = {
    vpc_id          = %s
    private_subnets = %s
    public_subnets  = %s
  }
}

output %s {
  value = var.%s
}
`, vpcID, privateSubnets, publicSubnets, q(tfrun.ToolVariable), tfrun.ToolVariable)
	return b.String()
}
