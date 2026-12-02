package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

// AWS targets are rendered as a CloudFormation template, applied with
// `aws cloudformation deploy`: the native format the aws CLI people already
// have applies, as ARM is for az and Infrastructure Manager for gcloud. An
// EKS cluster needs its network and roles first, so the template holds all of
// it, in the shape deploy/terraform/aws builds: a VPC across two zones with
// public and private subnets and one NAT gateway, the cluster and node roles,
// the cluster with an OIDC provider, the VPC CNI with NetworkPolicy enforced
// and the Pod Identity agent, and one managed node group of the file's size
// and count on the private subnets.

const (
	infraCFNFile = "cloudformation.json"
	// infraAWSNodeGroup is the managed node group the template creates.
	infraAWSNodeGroup = "differently"
	// infraAWSPreview is the change set apply creates to preview a deploy.
	infraAWSPreview = "differently-preview"
	infraAWSVPC     = "10.42.0.0/16"
)

// cfnTags is a CloudFormation tag list, sorted by key.
func cfnTags(labels map[string]string, extra ...string) []any {
	all := map[string]string{}
	for k, v := range labels {
		all[k] = v
	}
	for i := 0; i+1 < len(extra); i += 2 {
		all[extra[i]] = extra[i+1]
	}
	keys := make([]string, 0, len(all))
	for k := range all {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	tags := make([]any, 0, len(keys))
	for _, k := range keys {
		tags = append(tags, map[string]any{"Key": k, "Value": all[k]})
	}
	return tags
}

func cfnRef(name string) map[string]any { return map[string]any{"Ref": name} }

func cfnAtt(name, attribute string) map[string]any {
	return map[string]any{"Fn::GetAtt": []any{name, attribute}}
}

func cfnManagedPolicy(name string) map[string]any {
	return map[string]any{"Fn::Sub": "arn:${AWS::Partition}:iam::aws:policy/" + name}
}

func cfnZone(i int) map[string]any {
	return map[string]any{"Fn::Select": []any{i, map[string]any{"Fn::GetAZs": ""}}}
}

func cfnResource(kind string, properties map[string]any, dependsOn ...string) map[string]any {
	r := map[string]any{"Type": kind, "Properties": properties}
	if len(dependsOn) > 0 {
		r["DependsOn"] = dependsOn
	}
	return r
}

// renderCFN writes the target's CloudFormation template. Values from the file
// are plain strings, which CloudFormation never interpolates outside Fn::Sub,
// and no file value is put in an Fn::Sub.
func renderCFN(source string, f infraFile, t infraTarget) []byte {
	labels := f.labels()
	name := f.Cluster.Name
	tagged := func(extra ...string) []any { return cfnTags(labels, extra...) }
	nodes := f.Cluster.Nodes.Count
	resources := map[string]any{
		"Vpc": cfnResource("AWS::EC2::VPC", map[string]any{
			"CidrBlock": infraAWSVPC, "EnableDnsHostnames": true, "EnableDnsSupport": true, "Tags": tagged("Name", name)}),
		"InternetGateway":           cfnResource("AWS::EC2::InternetGateway", map[string]any{"Tags": tagged("Name", name)}),
		"InternetGatewayAttachment": cfnResource("AWS::EC2::VPCGatewayAttachment", map[string]any{"VpcId": cfnRef("Vpc"), "InternetGatewayId": cfnRef("InternetGateway")}),
		"PublicRouteTable":          cfnResource("AWS::EC2::RouteTable", map[string]any{"VpcId": cfnRef("Vpc"), "Tags": tagged("Name", name+"-public")}),
		"PublicRoute": cfnResource("AWS::EC2::Route", map[string]any{
			"RouteTableId": cfnRef("PublicRouteTable"), "DestinationCidrBlock": "0.0.0.0/0", "GatewayId": cfnRef("InternetGateway")}, "InternetGatewayAttachment"),
		"NatAddress": cfnResource("AWS::EC2::EIP", map[string]any{"Domain": "vpc", "Tags": tagged("Name", name+"-nat")}, "InternetGatewayAttachment"),
		"NatGateway": cfnResource("AWS::EC2::NatGateway", map[string]any{
			"AllocationId": cfnAtt("NatAddress", "AllocationId"), "SubnetId": cfnRef("PublicSubnet1"), "Tags": tagged("Name", name)}),
		"PrivateRouteTable": cfnResource("AWS::EC2::RouteTable", map[string]any{"VpcId": cfnRef("Vpc"), "Tags": tagged("Name", name+"-private")}),
		"PrivateRoute": cfnResource("AWS::EC2::Route", map[string]any{
			"RouteTableId": cfnRef("PrivateRouteTable"), "DestinationCidrBlock": "0.0.0.0/0", "NatGatewayId": cfnRef("NatGateway")}),
		"ClusterRole": cfnResource("AWS::IAM::Role", map[string]any{
			"AssumeRolePolicyDocument": map[string]any{"Version": "2012-10-17", "Statement": []any{map[string]any{
				"Effect": "Allow", "Principal": map[string]any{"Service": "eks.amazonaws.com"}, "Action": []any{"sts:AssumeRole", "sts:TagSession"}}}},
			"ManagedPolicyArns": []any{cfnManagedPolicy("AmazonEKSClusterPolicy")},
			"Tags":              tagged()}),
		"NodeRole": cfnResource("AWS::IAM::Role", map[string]any{
			"AssumeRolePolicyDocument": map[string]any{"Version": "2012-10-17", "Statement": []any{map[string]any{
				"Effect": "Allow", "Principal": map[string]any{"Service": "ec2.amazonaws.com"}, "Action": []any{"sts:AssumeRole"}}}},
			"ManagedPolicyArns": []any{cfnManagedPolicy("AmazonEKSWorkerNodePolicy"), cfnManagedPolicy("AmazonEKS_CNI_Policy"),
				cfnManagedPolicy("AmazonEC2ContainerRegistryReadOnly")},
			"Tags": tagged()}),
		"Cluster": cfnResource("AWS::EKS::Cluster", map[string]any{
			"Name":    name,
			"RoleArn": cfnAtt("ClusterRole", "Arn"),
			"ResourcesVpcConfig": map[string]any{
				"SubnetIds":             []any{cfnRef("PrivateSubnet1"), cfnRef("PrivateSubnet2"), cfnRef("PublicSubnet1"), cfnRef("PublicSubnet2")},
				"EndpointPublicAccess":  true,
				"EndpointPrivateAccess": true,
			},
			// Whoever deploys the stack administers the cluster, as the
			// creator of a GKE or AKS cluster does.
			"AccessConfig": map[string]any{"AuthenticationMode": "API_AND_CONFIG_MAP", "BootstrapClusterCreatorAdminPermissions": true},
			"Tags":         tagged()}),
		// The OIDC provider lets workloads take IAM roles (IRSA).
		"ClusterOidcProvider": cfnResource("AWS::IAM::OIDCProvider", map[string]any{
			"Url": cfnAtt("Cluster", "OpenIdConnectIssuerUrl"), "ClientIdList": []any{"sts.amazonaws.com"}, "Tags": tagged()}),
		// The VPC CNI enforces NetworkPolicy for sandbox egress, as GKE's
		// Dataplane V2 and AKS's Cilium do.
		"VpcCniAddon": cfnResource("AWS::EKS::Addon", map[string]any{
			"ClusterName": cfnRef("Cluster"), "AddonName": "vpc-cni", "ResolveConflicts": "OVERWRITE",
			"ConfigurationValues": `{"enableNetworkPolicy":"true"}`, "Tags": tagged()}),
		// The Pod Identity agent serves `setup workspace-storage aws --identity pod-identity`.
		"PodIdentityAgentAddon": cfnResource("AWS::EKS::Addon", map[string]any{
			"ClusterName": cfnRef("Cluster"), "AddonName": "eks-pod-identity-agent", "ResolveConflicts": "OVERWRITE", "Tags": tagged()}),
		"NodeGroup": cfnResource("AWS::EKS::Nodegroup", map[string]any{
			"ClusterName":   cfnRef("Cluster"),
			"NodegroupName": infraAWSNodeGroup,
			"NodeRole":      cfnAtt("NodeRole", "Arn"),
			"Subnets":       []any{cfnRef("PrivateSubnet1"), cfnRef("PrivateSubnet2")},
			"AmiType":       "AL2023_x86_64_STANDARD",
			"InstanceTypes": []any{f.machineType(t)},
			"ScalingConfig": map[string]any{"MinSize": nodes, "DesiredSize": nodes, "MaxSize": nodes},
			"Tags":          labels,
		}, "VpcCniAddon", "PodIdentityAgentAddon", "PrivateRoute"),
	}
	for i, cidr := range []string{"10.42.48.0/24", "10.42.49.0/24"} {
		n := fmt.Sprint(i + 1)
		resources["PublicSubnet"+n] = cfnResource("AWS::EC2::Subnet", map[string]any{
			"VpcId": cfnRef("Vpc"), "CidrBlock": cidr, "AvailabilityZone": cfnZone(i), "MapPublicIpOnLaunch": true,
			"Tags": tagged("Name", name+"-public-"+n, "kubernetes.io/role/elb", "1")})
		resources["PublicSubnet"+n+"Routes"] = cfnResource("AWS::EC2::SubnetRouteTableAssociation", map[string]any{
			"SubnetId": cfnRef("PublicSubnet" + n), "RouteTableId": cfnRef("PublicRouteTable")})
	}
	for i, cidr := range []string{"10.42.0.0/20", "10.42.16.0/20"} {
		n := fmt.Sprint(i + 1)
		resources["PrivateSubnet"+n] = cfnResource("AWS::EC2::Subnet", map[string]any{
			"VpcId": cfnRef("Vpc"), "CidrBlock": cidr, "AvailabilityZone": cfnZone(i),
			"Tags": tagged("Name", name+"-private-"+n, "kubernetes.io/role/internal-elb", "1")})
		resources["PrivateSubnet"+n+"Routes"] = cfnResource("AWS::EC2::SubnetRouteTableAssociation", map[string]any{
			"SubnetId": cfnRef("PrivateSubnet" + n), "RouteTableId": cfnRef("PrivateRouteTable")})
	}
	template := map[string]any{
		"AWSTemplateFormatVersion": "2010-09-09",
		"Description":              "EKS cluster " + name + " for Differently installation " + f.Installation + ", target " + t.Name + ".",
		"Metadata": map[string]any{
			"Generator": infraRenderMarker,
			"Source":    filepath.ToSlash(filepath.Base(source)),
			"Target":    t.Name,
			"Note":      "Do not edit this file: change the infrastructure file and render again.",
			"Apply":     infraApplyCommand(f, t, infraFormatNative, "."),
		},
		"Resources": resources,
		"Outputs": map[string]any{
			"ClusterArn": map[string]any{"Value": cfnAtt("Cluster", "Arn")},
			"Connect":    map[string]any{"Value": strings.Join(infraConnectCommand(installHost{}, f, t, f.infraContext(t)), " ")},
		},
	}
	b, err := json.MarshalIndent(template, "", "  ")
	if err != nil {
		panic(err) // only maps, slices, strings, bools and ints
	}
	return append(b, '\n')
}

// infraAWSTags are the stack's tags as `aws cloudformation deploy --tags`
// takes them; CloudFormation also puts them on every resource that takes
// tags.
func infraAWSTags(f infraFile) []string {
	labels := f.labels()
	var tags []string
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		tags = append(tags, k+"="+labels[k])
	}
	return tags
}

func infraAWSDeployCommand(f infraFile, t infraTarget, template string) []string {
	args := []string{"aws", "cloudformation", "deploy", "--template-file", template, "--stack-name", infraDeploymentName(f, t),
		"--capabilities", "CAPABILITY_IAM", "--no-fail-on-empty-changeset", "--tags"}
	return awsArgs(t, append(args, infraAWSTags(f)...)...)
}

// infraStack is what describe-stacks reports about the target's stack.
type infraStack struct {
	Exists bool
	Status string
	Tags   map[string]string
}

func readInfraStack(ctx context.Context, f infraFile, t infraTarget) (infraStack, error) {
	raw, err := toolRun(ctx, "aws", awsArgs(t, "cloudformation", "describe-stacks", "--stack-name", infraDeploymentName(f, t), "--output", "json")...)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "does not exist") {
			return infraStack{}, nil
		}
		return infraStack{}, err
	}
	var described struct {
		Stacks []struct {
			StackStatus string
			Tags        []struct{ Key, Value string }
		}
	}
	if json.Unmarshal([]byte(raw), &described) != nil || len(described.Stacks) != 1 {
		return infraStack{}, errors.New("aws returned an unreadable stack description")
	}
	s := infraStack{Exists: true, Status: described.Stacks[0].StackStatus, Tags: map[string]string{}}
	for _, tag := range described.Stacks[0].Tags {
		s.Tags[tag.Key] = tag.Value
	}
	return s, nil
}

// infraStackProblem explains why the target's stack must not be deployed,
// or returns "". A stack of another installation is left alone; a stack
// that failed or is busy is reported; and a cluster that exists without the
// stack was made elsewhere, so a new stack could not create it again.
func infraStackProblem(ctx context.Context, f infraFile, t infraTarget, clusterPresent bool) string {
	name := infraDeploymentName(f, t)
	stack, err := readInfraStack(ctx, f, t)
	switch {
	case err != nil:
		return "Could not read stack " + name + ": " + infraAWSProblem(err)
	case !stack.Exists || stack.Status == "REVIEW_IN_PROGRESS":
		if clusterPresent {
			return "Cluster " + f.Cluster.Name + " was not created by stack " + name + ", so the template cannot change it. Change it with the AWS tools, or use --add-only, which reports the difference and changes nothing."
		}
		return ""
	}
	if owner := stack.Tags["differently-installation"]; owner != f.Installation {
		return "Stack " + name + " exists and is not labelled for installation " + f.Installation + "; it is left alone. Use another target name, or another installation."
	}
	switch {
	case strings.HasSuffix(stack.Status, "_FAILED") || stack.Status == "ROLLBACK_COMPLETE":
		return "Stack " + name + " is " + stack.Status + ". See its events (aws cloudformation describe-stack-events), delete or fix it, then apply again."
	case strings.HasSuffix(stack.Status, "_IN_PROGRESS"):
		return "Stack " + name + " is " + stack.Status + ". Wait for it to finish, then apply again."
	}
	return ""
}

// previewAWS creates a change set for the template, describes it and deletes
// it, leaving no stack behind for a stack that did not exist.
func previewAWS(ctx context.Context, f infraFile, t infraTarget, template string) (string, error) {
	stack, err := readInfraStack(ctx, f, t)
	if err != nil {
		return "", errors.New(infraAWSProblem(err))
	}
	name := infraDeploymentName(f, t)
	kind := "UPDATE"
	if !stack.Exists || stack.Status == "REVIEW_IN_PROGRESS" {
		kind = "CREATE"
	}
	aws := func(args ...string) []string { return awsArgs(t, args...) }
	changeSet := []string{"--stack-name", name, "--change-set-name", infraAWSPreview}
	_, _ = runInstallCommand(ctx, nil, "aws", aws(append([]string{"cloudformation", "delete-change-set"}, changeSet...)...)...)
	defer func() {
		cleanup := context.WithoutCancel(ctx)
		_, _ = runInstallCommand(cleanup, nil, "aws", aws(append([]string{"cloudformation", "delete-change-set"}, changeSet...)...)...)
		if kind == "CREATE" {
			// The change set made an empty stack in REVIEW_IN_PROGRESS.
			_, _ = runInstallCommand(cleanup, nil, "aws", aws("cloudformation", "delete-stack", "--stack-name", name)...)
		}
	}()
	create := append([]string{"cloudformation", "create-change-set"}, changeSet...)
	create = append(create, "--change-set-type", kind, "--template-body", "file://"+template, "--capabilities", "CAPABILITY_IAM", "--tags")
	for _, tag := range infraAWSTags(f) {
		k, v, _ := strings.Cut(tag, "=")
		create = append(create, "Key="+k+",Value="+v)
	}
	if _, err := installExec(ctx, "aws cloudformation create-change-set", nil, "aws", aws(create...)...); err != nil {
		return "", err
	}
	waitErr := func() error {
		_, err := runInstallCommand(ctx, nil, "aws", aws(append([]string{"cloudformation", "wait", "change-set-create-complete"}, changeSet...)...)...)
		return err
	}()
	raw, err := installExec(ctx, "aws cloudformation describe-change-set", nil, "aws", aws(append(append([]string{"cloudformation", "describe-change-set"}, changeSet...), "--output", "json")...)...)
	if err != nil {
		return "", err
	}
	var described struct {
		Status, StatusReason string
		Changes              []struct {
			ResourceChange struct{ Action, LogicalResourceId, ResourceType, Replacement string }
		}
	}
	if json.Unmarshal(raw, &described) != nil {
		return "", errors.New("aws returned an unreadable change set")
	}
	if described.Status == "FAILED" {
		if strings.Contains(described.StatusReason, "didn't contain changes") || strings.Contains(described.StatusReason, "No updates") {
			return "No changes.", nil
		}
		return "", errors.New("the change set failed: " + described.StatusReason)
	}
	if waitErr != nil {
		return "", fmt.Errorf("the change set did not finish: %w", waitErr)
	}
	var lines []string
	for _, c := range described.Changes {
		r := c.ResourceChange
		line := r.Action + " " + r.LogicalResourceId + " (" + r.ResourceType + ")"
		if r.Replacement == "True" || r.Replacement == "Conditional" {
			line += ", replacement: " + strings.ToLower(r.Replacement)
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return "No changes.", nil
	}
	return kind + " stack " + name + ":\n" + strings.Join(lines, "\n"), nil
}
