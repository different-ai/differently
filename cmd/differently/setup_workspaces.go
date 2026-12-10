package main

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/different-ai/differently/internal/cloudadmin"
	"github.com/different-ai/differently/internal/config"
	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

type workspaceStorageOptions struct {
	apply, helmValues            bool
	secretName, secretKey        string
	pool, ownership, regionAlias string
	residency                    []string
}

func workspaceStorageCmd(manager *cloudadmin.WorkspaceStorage) *cobra.Command {
	root := &cobra.Command{
		Use: "workspace-storage", Short: "Plan or configure portable workspace storage on Azure Blob, Amazon S3, GCS or an S3-compatible service",
	}
	for _, driver := range []struct{ name, description string }{
		{"azure", "Use a private Azure Blob container with Entra identity"},
		{"gcs", "Use a private Google Cloud Storage bucket with a signing service account"},
		{"aws", "Use a private Amazon S3 bucket with the server's IAM role"},
		{"s3", "Connect an existing S3-compatible bucket"},
	} {
		req := cloudadmin.WorkspaceStorageRequest{Storage: config.WorkspaceConfig{Driver: driver.name}}
		if driver.name == "aws" {
			req.Storage.Driver, req.Storage.AWSIdentity = "s3", "default"
		}
		var options workspaceStorageOptions
		cmd := &cobra.Command{
			Use: driver.name, Short: driver.description, Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				if options.secretName != "" && !strings.HasPrefix(req.Storage.CredentialRef, "env:") {
					return errors.New("--existing-secret requires an env: credential reference")
				}
				if options.pool != "" && !options.helmValues {
					return errors.New("--storage-pool requires --helm-values")
				}
				plan, err := manager.Plan(cmd.Context(), req)
				if err != nil {
					return err
				}
				if options.pool != "" {
					if err := allocationStorageConfig(plan.Storage, options).Validate(); err != nil {
						return err
					}
				}
				out := cmd.OutOrStdout()
				if options.helmValues {
					out = cmd.ErrOrStderr()
				}
				if err := writeWorkspaceStoragePlan(out, plan, flagOutput == "json" && !options.helmValues); err != nil {
					return err
				}
				if options.apply {
					if err := manager.Apply(cmd.Context(), plan); err != nil {
						return err
					}
					fmt.Fprintf(cmd.ErrOrStderr(), "Applied %d cloud changes.\n", len(plan.Actions))
				}
				if options.helmValues {
					values, err := yaml.Marshal(workspaceHelmValues(plan, req, options))
					if err != nil {
						return err
					}
					_, err = cmd.OutOrStdout().Write(values)
					return err
				}
				return nil
			},
		}
		flags := cmd.Flags()
		if driver.name == "azure" {
			flags.StringVar(&req.Storage.Bucket, "container", "", "Azure Blob container name")
			flags.StringVar(&req.Scope, "subscription", "", "Azure subscription ID (default: active az subscription)")
			flags.StringVar(&req.Group, "resource-group", "", "Existing Azure resource group")
			flags.StringVar(&req.Account, "storage-account", "", "Azure storage account name")
			flags.StringVar(&req.Principal, "principal-object-id", "", "Entra object ID of the runtime identity")
			flags.StringVar(&req.PrincipalType, "principal-type", "service-principal", "Entra identity type (service-principal or user for local development)")
			flags.StringVar(&req.ClientID, "client-id", "", "Entra client ID for workload identity or a user-assigned managed identity")
			flags.StringVar(&req.Identity, "identity", "workload", "Runtime credential type (workload or default)")
		} else {
			flags.StringVar(&req.Storage.Bucket, "bucket", "", "Storage bucket name")
		}
		if driver.name == "gcs" {
			flags.StringVar(&req.Scope, "project", "", "Google Cloud project ID (default: active gcloud project)")
			flags.StringVar(&req.Storage.Signer, "signing-service-account", "", "Existing Google service account email for signed URLs")
			flags.StringVar(&req.Identity, "identity", "adc", "Kubernetes identity configuration (adc or gke)")
		}
		if driver.name == "aws" {
			flags.StringVar(&req.Scope, "account", "", "AWS account ID to check the aws CLI is signed in to (default: its current account)")
			flags.StringVar(&req.RoleARN, "role-arn", "", "Existing IAM role the server runs as")
			flags.StringVar(&req.Identity, "identity", "pod-identity", "How the server gets the role (pod-identity, irsa or default)")
			flags.StringVar(&req.Cluster, "cluster", "", "EKS cluster for the Pod Identity association (with --grant-runtime-access)")
			flags.StringVar(&req.ClusterRegion, "cluster-region", "", "EKS cluster region (default: the bucket's region)")
		}
		if driver.name == "s3" {
			flags.StringVar(&req.Storage.Endpoint, "endpoint", "", "S3-compatible HTTPS origin")
			flags.StringVar(&req.Storage.CredentialRef, "credential-ref", "env:DIFFERENTLY_WORKSPACE_S3", "Server reference to JSON with accessKey and secretKey")
			flags.StringVar(&options.secretName, "existing-secret", "", "Helm Kubernetes Secret name for an env: credential reference")
			flags.StringVar(&options.secretKey, "secret-key", "credentials.json", "Key in the existing Kubernetes Secret")
			flags.BoolVar(&req.Storage.AllowInsecureHTTP, "allow-insecure-http", false, "Allow HTTP for a private pilot endpoint")
		} else {
			flags.BoolVar(&req.Create, "create", false, "Include creating missing storage resources in the plan")
			flags.BoolVar(&req.GrantRuntimeAccess, "grant-runtime-access", false, "Include scoped IAM grants for the existing runtime identity")
			flags.StringVar(&req.ServiceAccount, "service-account", "", "Kubernetes service account name for the Helm values")
			flags.StringVar(&req.Namespace, "namespace", "", "Helm release namespace for the workload identity plan")
			flags.BoolVar(&options.apply, "apply", false, "Show the plan and apply its cloud changes without a prompt")
		}
		if driver.name == "azure" || driver.name == "gcs" {
			req.SoftDeleteDays = new(int)
			softDeleteRange := "0 or 1 to 365"
			if driver.name == "gcs" {
				softDeleteRange = "0 or 7 to 90"
			}
			flags.IntVar(req.SoftDeleteDays, "soft-delete-days", 7, "Days a created bucket or account keeps deleted and overwritten objects recoverable ("+softDeleteRange+"; 0 turns it off)")
		}
		flags.StringVar(&req.Storage.Region, "region", "", "Storage region (required when creating storage)")
		flags.StringVar(&req.Storage.Prefix, "prefix", "differently-workspaces", "Dedicated storage prefix")
		flags.StringSliceVar(&req.Storage.RelayPools, "relay-pools", nil, "Pools that transfer via the control plane's backend connections")
		flags.BoolVar(&options.helmValues, "helm-values", false, "Print reusable Helm values to stdout and the plan to stderr")
		flags.StringVar(&options.pool, "storage-pool", "", "export a registered allocation pool with this name")
		flags.StringVar(&options.ownership, "ownership", "imported", "record ownership as imported or managed")
		flags.StringVar(&options.regionAlias, "compute-region", "", "compute region used to match locality")
		flags.StringSliceVar(&options.residency, "residency", nil, "residency labels declared for the pool")
		root.AddCommand(cmd)
	}
	return root
}

func writeWorkspaceStoragePlan(out io.Writer, p cloudadmin.WorkspaceStoragePlan, jsonOutput bool) error {
	if jsonOutput {
		return cloudJSON(out, p)
	}
	var plan strings.Builder
	fmt.Fprintf(&plan, "Workspace storage (%s)\n  Scope    %s\n  Region   %s\n  Target   %s\n  Prefix   %s\n", p.Storage.Driver, p.Scope, p.Location, p.Target, p.Storage.Prefix)
	plan.WriteString("Runtime identity\n")
	for _, requirement := range p.Identity {
		fmt.Fprintln(&plan, "  "+requirement)
	}
	plan.WriteString("Retention\n")
	for _, retention := range p.Retention {
		fmt.Fprintln(&plan, "  "+retention)
	}
	plan.WriteString("Cloud changes\n")
	if len(p.Actions) == 0 {
		plan.WriteString("  None\n")
	}
	for _, action := range p.Actions {
		fmt.Fprintf(&plan, "  %s\n    %s", action.Description, action.CLI)
		for _, arg := range action.Args {
			fmt.Fprintf(&plan, " %q", arg)
		}
		fmt.Fprintln(&plan)
	}
	_, err := io.WriteString(out, plan.String())
	return err
}

func workspaceHelmValues(p cloudadmin.WorkspaceStoragePlan, req cloudadmin.WorkspaceStorageRequest, options workspaceStorageOptions) map[string]any {
	values := map[string]any{"config": map[string]any{"workspaces": p.Storage}}
	if options.pool != "" {
		values["config"] = map[string]any{"storage": allocationStorageConfig(p.Storage, options)}
	}
	server := map[string]any{}
	serviceAccount := map[string]any{}
	if req.ServiceAccount != "" {
		serviceAccount["name"] = req.ServiceAccount
	}
	if len(p.KubernetesIdentity) > 0 {
		serviceAccount["annotations"] = p.KubernetesIdentity
	}
	if len(serviceAccount) > 0 {
		values["serviceAccount"] = serviceAccount
	}
	if p.Storage.Driver == "azure" {
		if req.Identity == "workload" {
			server["podLabels"] = map[string]string{"azure.workload.identity/use": "true"}
		} else if req.ClientID != "" {
			server["extraEnv"] = []map[string]any{{"name": "AZURE_CLIENT_ID", "value": req.ClientID}}
		}
	}
	if p.Storage.Driver == "gcs" && req.Identity == "gke" {
		values["networkPolicy"] = map[string]any{"server": map[string]any{"egress": map[string]any{"gkeWorkloadIdentity": true}}}
	}
	if p.Storage.AWSIdentity != "" {
		switch req.Identity {
		case "pod-identity":
			values["networkPolicy"] = map[string]any{"server": map[string]any{"egress": map[string]any{"eksPodIdentity": true}}}
		case "default":
			values["networkPolicy"] = map[string]any{"server": map[string]any{"egress": map[string]any{"awsInstanceMetadata": true}}}
		}
	}
	if options.secretName != "" {
		server["extraEnv"] = []map[string]any{{
			"name": strings.TrimPrefix(p.Storage.CredentialRef, "env:"),
			"valueFrom": map[string]any{"secretKeyRef": map[string]string{
				"name": options.secretName, "key": options.secretKey,
			}},
		}}
	}
	if len(server) > 0 {
		values["server"] = server
	}
	return values
}

func allocationStorageConfig(store config.WorkspaceConfig, opts workspaceStorageOptions) config.StorageConfig {
	return config.StorageConfig{Catalog: opts.pool, Pools: []config.StoragePoolConfig{
		{Name: opts.pool, Ownership: opts.ownership, ComputeRegion: opts.regionAlias, Residency: opts.residency, Store: store},
	}}
}
