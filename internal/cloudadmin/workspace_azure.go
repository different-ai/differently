package cloudadmin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

func (m *WorkspaceStorage) azureWorkspace(ctx context.Context, r WorkspaceStorageRequest, p *WorkspaceStoragePlan) error {
	if !storageAccountName.MatchString(r.Account) || !storageGroupName.MatchString(r.Group) || strings.HasPrefix(r.Group, "-") {
		return errors.New("enter an Azure storage account name and an existing resource group")
	}
	if r.Scope != "" && !subscriptionID.MatchString(r.Scope) {
		return errors.New("enter an Azure subscription ID")
	}
	if !subscriptionID.MatchString(r.Principal) || (r.ClientID != "" && !subscriptionID.MatchString(r.ClientID)) {
		return errors.New("enter the runtime Entra principal object ID and, when used, its client ID")
	}
	switch r.PrincipalType {
	case "", "service-principal":
		r.PrincipalType = "ServicePrincipal"
	case "user":
		r.PrincipalType = "User"
	default:
		return errors.New("Azure principal type must be service-principal or user")
	}
	if r.Identity == "workload" && r.PrincipalType != "ServicePrincipal" {
		return errors.New("Azure workload identity needs a service principal")
	}
	if r.Identity == "workload" && r.ClientID == "" {
		return errors.New("Azure workload identity needs the Entra client ID")
	}
	if r.Identity != "workload" && r.Identity != "default" {
		return errors.New("Azure identity must be workload or default")
	}
	softDelete := r.softDeleteDays()
	if softDelete < 0 || softDelete > 365 {
		return errors.New("Azure blob soft delete must be 0 (off) or 1 to 365 days")
	}
	var account struct{ ID, Name, TenantID string }
	args := []string{"account", "show"}
	if r.Scope != "" {
		args = append(args, "--subscription", r.Scope)
	}
	if err := m.read(ctx, &account, "az", args...); err != nil {
		return fmt.Errorf("select an Azure subscription with az login: %w", err)
	}
	if !subscriptionID.MatchString(account.ID) || !subscriptionID.MatchString(account.TenantID) {
		return errors.New("Azure CLI did not return the selected subscription and tenant IDs")
	}
	p.Scope = fmt.Sprintf("%s (%s), tenant %s, resource group %s", account.Name, account.ID, account.TenantID, r.Group)
	subscription := []string{"--subscription", account.ID}
	resource := append([]string{"--resource-group", r.Group}, subscription...)
	var storage []struct {
		Name, ID, Location    string
		AllowBlobPublicAccess *bool
		PrimaryEndpoints      struct{ Blob string }
	}
	if err := m.read(ctx, &storage, "az", append([]string{"storage", "account", "list"}, resource...)...); err != nil {
		return fmt.Errorf("list Azure storage accounts in %s: %w", r.Group, err)
	}

	var accountID string
	for _, a := range storage {
		if a.Name != r.Account {
			continue
		}
		if a.AllowBlobPublicAccess == nil || *a.AllowBlobPublicAccess {
			return errors.New("the existing Azure account must explicitly disable anonymous blob access")
		}
		if r.Storage.Region != "" && !strings.EqualFold(r.Storage.Region, a.Location) {
			return fmt.Errorf("Azure account is in %s, expected %s", a.Location, r.Storage.Region)
		}
		accountID, p.Storage.Endpoint, p.Location = a.ID, a.PrimaryEndpoints.Blob, a.Location
		break
	}
	accountExists := accountID != ""
	if !accountExists {
		if !r.Create || r.Storage.Region == "" {
			return errors.New("Azure storage account was not found in the selected group; creation needs --create and --region")
		}
		var cloud struct {
			Suffixes struct{ StorageEndpoint string }
		}
		if err := m.read(ctx, &cloud, "az", "cloud", "show"); err != nil {
			return err
		}
		p.Storage.Endpoint = "https://" + r.Account + ".blob." + cloud.Suffixes.StorageEndpoint
		accountID = fmt.Sprintf("/subscriptions/%s/resourceGroups/%s/providers/Microsoft.Storage/storageAccounts/%s", account.ID, r.Group, r.Account)
		p.action("Create Azure storage account (Standard_LRS)", "az", append([]string{
			"storage", "account", "create", "--name", r.Account, "--location", r.Storage.Region, "--sku", "Standard_LRS",
			"--kind", "StorageV2", "--min-tls-version", "TLS1_2", "--https-only", "true",
			"--allow-blob-public-access", "false", "--allow-shared-key-access", "false",
		}, resource...)...)
		// The same default as a new GCS bucket, so a deleted or overwritten
		// workspace object is recoverable for the same time on both clouds.
		if softDelete > 0 {
			p.action(fmt.Sprintf("Enable blob soft delete for %d days", softDelete), "az", append([]string{
				"storage", "account", "blob-service-properties", "update", "--account-name", r.Account,
				"--enable-delete-retention", "true", "--delete-retention-days", strconv.Itoa(softDelete),
			}, resource...)...)
		}
		p.Retention = append(p.Retention, "New Azure account has "+softDeleteNote(softDelete)+", with no immutability or lifecycle expiry. A subsequent plan displays the account policies.")
	}
	p.Storage.AzureIdentity = r.Identity
	p.Storage.Region = p.Location
	p.Target = strings.TrimRight(p.Storage.Endpoint, "/") + "/" + p.Storage.Bucket
	if err := p.Storage.Validate(); err != nil {
		return err
	}

	containerScope := accountID + "/blobServices/default/containers/" + p.Storage.Bucket
	blobResource := append([]string{"--storage-account", r.Account}, resource...)
	containerExists := false
	if accountExists {
		var containers []struct {
			Name, PublicAccess                  string
			HasImmutabilityPolicy, HasLegalHold bool
		}
		if err := m.read(ctx, &containers, "az", append([]string{"storage", "container-rm", "list"}, blobResource...)...); err != nil {
			return err
		}
		for _, c := range containers {
			if c.Name != p.Storage.Bucket {
				continue
			}
			if (c.PublicAccess != "" && !strings.EqualFold(c.PublicAccess, "none")) || c.HasImmutabilityPolicy || c.HasLegalHold {
				return errors.New("use a private Azure container that allows conditional writes and staging cleanup")
			}
			containerExists = true
		}
		blobProperties := append([]string{"--account-name", r.Account}, resource...)
		if err := m.azureRetention(ctx, p, blobProperties); err != nil {
			return err
		}
	}
	if !containerExists {
		if !r.Create {
			return errors.New("Azure container was not found; pass --create to create it")
		}
		p.action("Create private blob container", "az", append([]string{
			"storage", "container-rm", "create", "--name", p.Storage.Bucket, "--public-access", "off", "--fail-on-exist",
		}, blobResource...)...)
	}
	p.Identity = []string{
		"Entra principal " + r.Principal + " needs Storage Blob Data Contributor at " + containerScope,
		"Entra principal " + r.Principal + " needs Storage Blob Delegator at " + accountID,
	}
	if r.Identity == "workload" {
		p.KubernetesIdentity = map[string]string{
			"azure.workload.identity/client-id": r.ClientID, "azure.workload.identity/tenant-id": account.TenantID,
		}
		namespace, name := r.workloadSubject()
		p.Identity = append(p.Identity, fmt.Sprintf("Federate the cluster's OIDC issuer and subject system:serviceaccount:%s:%s with client %s.", namespace, name, r.ClientID))
	} else {
		p.Identity = append(p.Identity, "The server uses the Azure default credential chain. Use a managed identity, an environment credential, or a signed-in Azure CLI user for local development.")
		if r.ClientID != "" {
			p.Identity = append(p.Identity, "Preferred managed identity client ID "+r.ClientID+".")
		}
	}
	if !r.GrantRuntimeAccess {
		return nil
	}
	if err := m.azureStorageRole(ctx, p, r.Principal, r.PrincipalType, accountID, "Storage Blob Delegator", accountExists, subscription); err != nil {
		return err
	}
	return m.azureStorageRole(ctx, p, r.Principal, r.PrincipalType, containerScope, "Storage Blob Data Contributor", containerExists, subscription)
}

func (m *WorkspaceStorage) azureRetention(ctx context.Context, p *WorkspaceStoragePlan, args []string) error {
	var properties struct {
		DeleteRetentionPolicy          json.RawMessage
		ContainerDeleteRetentionPolicy json.RawMessage
		IsVersioningEnabled            bool
	}
	if err := m.read(ctx, &properties, "az", append([]string{"storage", "account", "blob-service-properties", "show"}, args...)...); err != nil {
		return fmt.Errorf("read Azure Blob retention: %w", err)
	}
	p.Retention = append(p.Retention, fmt.Sprintf("Azure blob soft delete %s; container soft delete %s; versioning %t.",
		jsonSetting(properties.DeleteRetentionPolicy), jsonSetting(properties.ContainerDeleteRetentionPolicy), properties.IsVersioningEnabled))
	var policy map[string]any
	err := m.read(ctx, &policy, "az", append([]string{"storage", "account", "management-policy", "show"}, args...)...)
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || (!strings.Contains(string(exit.Stderr), "(ManagementPolicyNotFound)") && !strings.Contains(string(exit.Stderr), "(ResourceNotFound)")) {
			return fmt.Errorf("read Azure Blob lifecycle policy: %w", err)
		}
	}
	raw, err := json.Marshal(policy)
	if err != nil {
		return err
	}
	p.Retention = append(p.Retention, "Azure lifecycle policy "+jsonSetting(raw)+".")
	return nil
}

func (m *WorkspaceStorage) azureStorageRole(ctx context.Context, p *WorkspaceStoragePlan, principal, principalType, scope, role string, exists bool, subscription []string) error {
	if exists {
		var bindings []struct{ PrincipalID, Scope, RoleDefinitionName, Condition string }
		if err := m.read(ctx, &bindings, "az", append([]string{
			"role", "assignment", "list", "--scope", scope, "--include-inherited",
		}, subscription...)...); err != nil {
			return err
		}
		for _, b := range bindings {
			if strings.EqualFold(b.PrincipalID, principal) && strings.EqualFold(b.Scope, scope) && b.RoleDefinitionName == role && b.Condition == "" {
				return nil
			}
		}
	}
	p.action("Grant "+role+" to the runtime identity", "az", append([]string{
		"role", "assignment", "create", "--scope", scope, "--role", role, "--assignee-object-id", principal, "--assignee-principal-type", principalType,
	}, subscription...)...)
	return nil
}
