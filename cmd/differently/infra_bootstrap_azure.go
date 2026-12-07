package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/different-ai/differently/internal/rights"
)

// The Azure bootstrap is one ARM template for every installation, generated
// here and committed at deploy/bootstrap/azure.json, where Deploy to Azure
// reads it from each release's tag. It deploys at subscription scope, but
// everything it creates goes into the subscription the setup names (nested
// deployments with that subscriptionId), whatever subscription the portal
// form shows:
//
//   - the target's resource group;
//   - the state account cloud apply would create, with its settings, and its
//     tfstate container;
//   - the runner's user-assigned identity, with the rights this release
//     declares for it (runnerRights, deploy/bootstrap/rights.json), generated
//     from that declaration and recorded in the state deployment's outputs:
//     Contributor on the resource group, Role Based Access Control
//     Administrator there conditioned to assign only Network Contributor (the
//     one role the rendered AKS configuration assigns) to service principals
//     other than the runner itself, Storage Blob Data Contributor on the
//     state account, and a custom role on the subscription that only
//     registers the resource providers the cluster needs (cloud apply
//     registers them before a first apply);
//   - a deployment script, as that identity, that checks the release and
//     runs its `differently cloud bootstrap run`: that compares the rights
//     the release needs with the recorded approval, stops with a new
//     approval link when it needs more, and runs cloud apply otherwise.

// Built-in Azure role definitions the template assigns, by their fixed IDs.
const (
	azureRoleContributor        = "b24988ac-6180-42a0-ab88-20f7382dd24c"
	azureRoleAccessAdmin        = "f58310d9-a9f6-439a-9e8d-f62e7b41a168" // Role Based Access Control Administrator
	azureRoleBlobContributor    = "ba92f5b4-2d11-453d-a403-e96b0029c9fe" // Storage Blob Data Contributor
	azureRoleNetworkContributor = "4d97b98b-1d4f-4787-a291-c67834d212e7"
)

// azureBuiltInRoles are the built-in roles a declared set may name, by the
// name the portal shows. A declared role missing here cannot be granted by
// the template, and generating it fails.
var azureBuiltInRoles = map[string]string{
	"Contributor": azureRoleContributor,
	"Role Based Access Control Administrator": azureRoleAccessAdmin,
	"Storage Blob Data Contributor":           azureRoleBlobContributor,
	"Network Contributor":                     azureRoleNetworkContributor,
}

func azureRoleID(name string) string {
	id, ok := azureBuiltInRoles[name]
	if !ok {
		panic("the Azure bootstrap cannot grant the role " + name + ": add its ID to azureBuiltInRoles")
	}
	return id
}

// azureAssignOnly is the condition on the runner's Role Based Access Control
// Administrator assignment, in Microsoft's documented form for delegating
// role assignments with conditions: it may add and remove only the given
// roles, only for service principals, and never for the principal self (an
// ARM expression, the runner's own principal ID). It returns an ARM
// expression that evaluates to the condition.
func azureAssignOnly(roles []string, self string) string {
	ids := make([]string, len(roles))
	for i, role := range roles {
		ids[i] = azureRoleID(role)
	}
	set := strings.Join(ids, ", ")
	const me = "\x00self\x00"
	clause := func(action, source string) string {
		return fmt.Sprintf("((!(ActionMatches{'Microsoft.Authorization/roleAssignments/%s'})) OR "+
			"(@%s[Microsoft.Authorization/roleAssignments:RoleDefinitionId] ForAnyOfAnyValues:GuidEquals {%s} AND "+
			"@%s[Microsoft.Authorization/roleAssignments:PrincipalType] ForAnyOfAnyValues:StringEqualsIgnoreCase {'ServicePrincipal'} AND "+
			"@%s[Microsoft.Authorization/roleAssignments:PrincipalId] ForAnyOfAllValues:GuidNotEquals {%s}))",
			action, source, set, source, source, me)
	}
	parts := strings.Split(clause("write", "Request")+" AND "+clause("delete", "Resource"), me)
	args := make([]string, 0, 2*len(parts))
	for i, part := range parts {
		if i > 0 {
			args = append(args, self)
		}
		args = append(args, "'"+strings.ReplaceAll(part, "'", "''")+"'")
	}
	return "[concat(" + strings.Join(args, ", ") + ")]"
}

// azureRegisterActions are what the runner may do on the subscription:
// register the resource providers the cluster needs, and read them.
func azureRegisterActions() []string {
	actions := make([]string, 0, len(infraAKSProviders)+1)
	for _, namespace := range infraAKSProviders {
		actions = append(actions, namespace+"/register/action")
	}
	return append(actions, "Microsoft.Resources/subscriptions/providers/read")
}

// azureRunnerScript is what the deployment script runs. Every download is
// checked against its SHA-256 before it is unpacked or run, and nothing is
// piped to a shell.
func azureRunnerScript() string {
	var tools strings.Builder
	for _, tool := range bootstrapTools {
		if tool.Member == "" {
			fmt.Fprintf(&tools, "fetch %s %s \"$bin/%s\"\nchmod 0755 \"$bin/%s\"\n", tool.URL, tool.SHA256, tool.Name, tool.Name)
			continue
		}
		fmt.Fprintf(&tools, "fetch %s %s \"$work/%s.tar.gz\"\ntar -xzf \"$work/%s.tar.gz\" -C \"$work\" %s\ninstall -m 0755 \"$work/%s\" \"$bin/%s\"\n",
			tool.URL, tool.SHA256, tool.Name, tool.Name, tool.Member, tool.Member, tool.Name)
	}
	return `#!/bin/bash
# Differently's runner: checks where it is and what it downloads, then runs
# the release's runner for one target, as this deployment's identity.
set -euo pipefail
umask 077
fail() { echo "differently: $*" >&2; exit 1; }

here=$(az account show --query id --output tsv)
[ "$here" = "$DIFFERENTLY_SUBSCRIPTION" ] ||
  fail "this runs in subscription $here, not $DIFFERENTLY_SUBSCRIPTION from the setup; nothing was downloaded or created"
[ "$DIFFERENTLY_SETUP_VERSION" = "` + fmt.Sprint(bootstrapSetupVersion) + `" ] ||
  fail "this template reads setup version ` + fmt.Sprint(bootstrapSetupVersion) + `; copy the setup again from differently cloud bootstrap"
case "$DIFFERENTLY_RELEASE" in
  v[0-9]*.[0-9]*.[0-9]*) ;;
  *) fail "$DIFFERENTLY_RELEASE is not a release" ;;
esac
case "$DIFFERENTLY_RELEASE$DIFFERENTLY_RELEASE_SHA256" in
  *[!A-Za-z0-9.-]*) fail "the release or its SHA-256 has characters neither may have" ;;
esac

# New role assignments take a few minutes to reach every region.
for _ in $(seq 1 30); do
  az aks list --resource-group "$DIFFERENTLY_RESOURCE_GROUP" --output none 2>/dev/null && break
  sleep 20
done

work=$(mktemp -d)
bin="$work/bin"
mkdir -p "$bin" "$work/home"
export PATH="$bin:$PATH" HOME="$work/home"
fetch() {
  curl --proto '=https' --tlsv1.2 --fail --silent --show-error --location --retry 3 --output "$3" "$1"
  got=$(sha256sum "$3" | cut -d ' ' -f 1)
  [ "$got" = "$2" ] || fail "$1 does not match its SHA-256 (expected $2, got $got); nothing was run"
}

name="differently_${DIFFERENTLY_RELEASE}_linux_amd64"
fetch "https://github.com/` + bootstrapRepository + `/releases/download/$DIFFERENTLY_RELEASE/$name.tar.gz" "$DIFFERENTLY_RELEASE_SHA256" "$work/differently.tar.gz"
tar -xzf "$work/differently.tar.gz" -C "$work" "$name/differently"
install -m 0755 "$work/$name/differently" "$bin/differently"
` + tools.String() + `
# The release decides what its runner does: it checks that the approval
# gave it every right it needs, and stops with a new approval link if not,
# before it changes anything; then it runs cloud apply for the one target.
printf '%s' "$DIFFERENTLY_SETUP" >"$work/setup.json"
cd "$work"
differently cloud bootstrap run --setup setup.json

az aks show --resource-group "$DIFFERENTLY_RESOURCE_GROUP" --name "$DIFFERENTLY_CLUSTER" \
  --query "{cluster: id, fqdn: fqdn, kubernetesVersion: currentKubernetesVersion}" --output json >"$AZ_SCRIPTS_OUTPUT_PATH"
`
}

// azureBootstrapTemplate is the template's JSON, deterministic, as committed.
// The script keeps its > and & as they are, for the person reading it.
func azureBootstrapTemplate() []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(azureBootstrapDocument()); err != nil {
		panic(err) // a map of strings and slices always encodes
	}
	return b.Bytes()
}

type armObject = map[string]any

func armParam(kind, description string) armObject {
	return armObject{"type": kind, "metadata": armObject{"description": description}}
}

// armDeployment is a nested deployment with its own parameters, evaluated
// in its own scope.
func armDeployment(name string, scope armObject, depends []string, params armObject, template armObject) armObject {
	values := armObject{}
	for key, value := range params {
		values[key] = armObject{"value": value}
	}
	d := armObject{
		"type": "Microsoft.Resources/deployments", "apiVersion": "2022-09-01", "name": name,
		"properties": armObject{
			"mode":                        "Incremental",
			"expressionEvaluationOptions": armObject{"scope": "inner"},
			"parameters":                  values,
			"template":                    template,
		},
	}
	for key, value := range scope {
		d[key] = value
	}
	if len(depends) > 0 {
		d["dependsOn"] = depends
	}
	return d
}

func armTemplate(schema string, params armObject, resources []armObject, outputs armObject) armObject {
	t := armObject{
		"$schema":        "https://schema.management.azure.com/schemas/" + schema,
		"contentVersion": "1.0.0.0",
		"parameters":     params,
		"resources":      resources,
	}
	if outputs != nil {
		t["outputs"] = outputs
	}
	return t
}

const (
	armSubscriptionSchema = "2018-05-01/subscriptionDeploymentTemplate.json#"
	armGroupSchema        = "2019-04-01/deploymentTemplate.json#"
)

func armRoleAssignment(name, role, principal string, extra, properties armObject) armObject {
	props := armObject{
		"roleDefinitionId": role,
		"principalId":      principal,
		"principalType":    "ServicePrincipal",
	}
	for key, value := range properties {
		props[key] = value
	}
	a := armObject{"type": "Microsoft.Authorization/roleAssignments", "apiVersion": "2022-04-01", "name": name, "properties": props}
	for key, value := range extra {
		a[key] = value
	}
	return a
}

// azureRunnerGrants turns the runner's declared rights into the template's
// role assignments in the resource group and on the state account, and the
// actions of its custom role on the subscription. A grant the template
// cannot give stops generation, so the template and the declaration never
// differ.
func azureRunnerGrants(set rights.Set, principal, identity, account string) (assignments []armObject, subscription []string) {
	role := func(name string) string {
		return "[subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '" + azureRoleID(name) + "')]"
	}
	slug := func(name string) string { return strings.ToLower(strings.ReplaceAll(name, " ", "-")) }
	for _, g := range set.Grants {
		if g.Condition != "" {
			panic("the Azure bootstrap gives no conditioned grant: " + g.Words())
		}
		why := armObject{"description": "Differently's runner: " + g.Why + "."}
		switch {
		case g.Scope == scopeSubscription && g.Role == "" && len(g.Assigns) == 0:
			subscription = append(subscription, g.Actions...)
		case g.Scope == scopeResourceGroup && g.Role != "" && len(g.Actions) == 0:
			if len(g.Assigns) > 0 {
				// The condition is on the assignment, so the portal shows it
				// beside the role.
				why["condition"] = azureAssignOnly(g.Assigns, strings.Trim(principal, "[]"))
				why["conditionVersion"] = "2.0"
				why["description"] = "Differently's runner may assign only " + strings.Join(g.Assigns, ", ") +
					", to service principals other than itself: it " + g.Why + "."
			}
			assignments = append(assignments, armRoleAssignment("[guid(resourceGroup().id, parameters('identity'), '"+slug(g.Role)+"')]",
				role(g.Role), principal, armObject{"dependsOn": []string{identity}}, why))
		case g.Scope == scopeStateAccount && g.Role != "" && len(g.Actions) == 0 && len(g.Assigns) == 0:
			assignments = append(assignments, armRoleAssignment("[guid(resourceId('Microsoft.Storage/storageAccounts', parameters('stateAccount')), parameters('identity'), '"+slug(g.Role)+"')]",
				role(g.Role), principal, armObject{
					"scope":     "[format('Microsoft.Storage/storageAccounts/{0}', parameters('stateAccount'))]",
					"dependsOn": []string{identity, account},
				}, why))
		default:
			panic("the Azure bootstrap cannot give the declared grant " + g.Words())
		}
	}
	return assignments, subscription
}

// armData is a value as an ARM template carries it unevaluated: a string
// that begins with [ would be read as an expression, so none may.
func armData(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			if strings.HasPrefix(v, "[") {
				panic("ARM would evaluate " + v)
			}
		case []any:
			for _, e := range v {
				walk(e)
			}
		case map[string]any:
			for _, e := range v {
				walk(e)
			}
		}
	}
	walk(out)
	return out
}

func azureBootstrapDocument() armObject {
	str := func(description string) armObject { return armParam("string", description) }
	obj := func(description string) armObject { return armParam("object", description) }

	// What the runner may do: this release's declaration, which the
	// template grants and records as it is.
	declared := runnerRights("azure", runnerCluster)
	identity := "[resourceId('Microsoft.ManagedIdentity/userAssignedIdentities', parameters('identity'))]"
	account := "[resourceId('Microsoft.Storage/storageAccounts', parameters('stateAccount'))]"
	principal := "[reference(resourceId('Microsoft.ManagedIdentity/userAssignedIdentities', parameters('identity')), '2023-01-31').principalId]"
	assignments, providerActions := azureRunnerGrants(*declared, principal, identity, account)

	// Subscription: the resource group and the custom role that registers
	// providers.
	prepare := armTemplate(armSubscriptionSchema,
		armObject{"group": str("The target's resource group."), "location": str("The target's region."), "tags": obj("Ownership tags.")},
		[]armObject{
			{"type": "Microsoft.Resources/resourceGroups", "apiVersion": "2022-09-01", "name": "[parameters('group')]",
				"location": "[parameters('location')]", "tags": "[parameters('tags')]"},
			{"type": "Microsoft.Authorization/roleDefinitions", "apiVersion": "2022-04-01",
				"name": "[guid(subscription().id, 'differently-resource-providers')]",
				"properties": armObject{
					"roleName":    "[format('Differently: register resource providers ({0})', subscription().subscriptionId)]",
					"description": "Registers the resource providers a Differently cluster needs, and nothing else.",
					"type":        "CustomRole",
					"permissions": []armObject{{"actions": providerActions, "notActions": []string{}}},
					"assignableScopes": []string{
						"[subscription().id]",
					},
				}},
		}, nil)

	// Resource group: the identity, the state account and the roles there.
	// Its outputs record the rights it gave, where the runner reads them
	// (azureApprovalForm).
	state := armTemplate(armGroupSchema,
		armObject{"identity": str("The runner's identity."), "stateAccount": str("The state account."), "location": str("The target's region."), "tags": obj("Ownership tags."),
			"rights": obj("The rights this template gives the runner, as its release declares them.")},
		append([]armObject{
			{"type": "Microsoft.ManagedIdentity/userAssignedIdentities", "apiVersion": "2023-01-31", "name": "[parameters('identity')]",
				"location": "[parameters('location')]", "tags": "[parameters('tags')]"},
			{"type": "Microsoft.Storage/storageAccounts", "apiVersion": "2023-05-01", "name": "[parameters('stateAccount')]",
				"location": "[parameters('location')]", "tags": "[parameters('tags')]",
				"kind": "StorageV2", "sku": armObject{"name": "Standard_LRS"},
				"properties": armObject{
					"minimumTlsVersion":        "TLS1_2",
					"allowBlobPublicAccess":    false,
					"allowSharedKeyAccess":     false,
					"supportsHttpsTrafficOnly": true,
				}},
			{"type": "Microsoft.Storage/storageAccounts/blobServices", "apiVersion": "2023-05-01",
				"name": "[format('{0}/default', parameters('stateAccount'))]", "dependsOn": []string{account},
				"properties": armObject{"isVersioningEnabled": true}},
			{"type": "Microsoft.Storage/storageAccounts/blobServices/containers", "apiVersion": "2023-05-01",
				"name":       "[format('{0}/default/tfstate', parameters('stateAccount'))]",
				"dependsOn":  []string{"[resourceId('Microsoft.Storage/storageAccounts/blobServices', parameters('stateAccount'), 'default')]"},
				"properties": armObject{"publicAccess": "None"}},
		}, assignments...),
		armObject{
			"principalId": armObject{"type": "string", "value": principal},
			"clientId":    armObject{"type": "string", "value": "[reference(resourceId('Microsoft.ManagedIdentity/userAssignedIdentities', parameters('identity')), '2023-01-31').clientId]"},
			"identityId":  armObject{"type": "string", "value": identity},
			"rights":      armObject{"type": "object", "value": "[parameters('rights')]"},
		})
	// Subscription: the runner may register the providers.
	register := armTemplate(armSubscriptionSchema,
		armObject{"principalId": str("The runner's identity.")},
		[]armObject{armRoleAssignment("[guid(subscription().id, parameters('principalId'), 'differently-resource-providers')]",
			"[subscriptionResourceId('Microsoft.Authorization/roleDefinitions', guid(subscription().id, 'differently-resource-providers'))]",
			"[parameters('principalId')]", nil, nil)}, nil)

	// Resource group: the runner.
	script := armObject{
		"type": "Microsoft.Resources/deploymentScripts", "apiVersion": "2023-08-01", "name": "[parameters('script')]",
		"location": "[parameters('location')]", "tags": "[parameters('tags')]", "kind": "AzureCLI",
		"identity": armObject{"type": "UserAssigned", "userAssignedIdentities": armObject{"[parameters('identityId')]": armObject{}}},
		"properties": armObject{
			"azCliVersion":      bootstrapAzureCLI,
			"forceUpdateTag":    "[parameters('run')]",
			"timeout":           "PT2H",
			"retentionInterval": "PT1H",
			"cleanupPreference": "OnSuccess",
			"environmentVariables": []armObject{
				{"name": "DIFFERENTLY_SETUP", "value": "[parameters('setup')]"},
				{"name": "DIFFERENTLY_SETUP_VERSION", "value": "[parameters('setupVersion')]"},
				{"name": "DIFFERENTLY_CLUSTER", "value": "[parameters('cluster')]"},
				{"name": "DIFFERENTLY_RELEASE", "value": "[parameters('release')]"},
				{"name": "DIFFERENTLY_RELEASE_SHA256", "value": "[parameters('sha256')]"},
				{"name": "DIFFERENTLY_SUBSCRIPTION", "value": "[subscription().subscriptionId]"},
				{"name": "DIFFERENTLY_RESOURCE_GROUP", "value": "[resourceGroup().name]"},
				// OpenTofu's azurerm provider and backend sign in as the
				// deployment's identity.
				{"name": "ARM_USE_MSI", "value": "true"},
				{"name": "ARM_CLIENT_ID", "value": "[parameters('clientId')]"},
			},
			"scriptContent": azureRunnerScript(),
		},
	}
	runner := armTemplate(armGroupSchema,
		armObject{
			"script": str("The deployment script's name."), "location": str("The target's region."), "tags": obj("Ownership tags."),
			"identityId": str("The runner's identity."), "clientId": str("Its client ID."), "run": str("Changes on every deployment."),
			"setup": str("The setup, as it was pasted."), "setupVersion": str("The setup's version."),
			"cluster": str("The cluster."), "release": str("The Differently release."), "sha256": str("Its SHA-256."),
		},
		[]armObject{script},
		armObject{"result": armObject{"type": "object",
			"value": "[reference(resourceId('Microsoft.Resources/deploymentScripts', parameters('script')), '2023-08-01').outputs]"}})

	inTarget := armObject{"subscriptionId": "[variables('account')]", "location": "[variables('location')]"}
	inGroup := armObject{"subscriptionId": "[variables('account')]", "resourceGroup": "[variables('group')]"}
	deployment := func(step string) string {
		return "[format('differently-{0}-" + step + "', take(variables('target').name, 40))]"
	}
	deploymentID := func(step string, group bool) string {
		if group {
			return "[resourceId(variables('account'), variables('group'), 'Microsoft.Resources/deployments', format('differently-{0}-" + step + "', take(variables('target').name, 40)))]"
		}
		return "[subscriptionResourceId(variables('account'), 'Microsoft.Resources/deployments', format('differently-{0}-" + step + "', take(variables('target').name, 40)))]"
	}
	stateOutputs := "reference(resourceId(variables('account'), variables('group'), 'Microsoft.Resources/deployments', format('differently-{0}-state', take(variables('target').name, 40))), '2022-09-01').outputs"

	doc := armTemplate(armSubscriptionSchema,
		armObject{
			"setup": armObject{"type": "string", "minLength": 2, "metadata": armObject{
				"description": "Paste the setup that differently cloud bootstrap or the install wizard gives: the target from differently.yaml, the Differently release that runs, its SHA-256 and the state account.",
			}},
			"run": armObject{"type": "string", "defaultValue": "[utcNow()]", "metadata": armObject{
				"description": "Leave as it is: it changes on every deployment, so deploying again runs cloud apply again.",
			}},
		},
		[]armObject{
			armDeployment(deployment("prepare"), inTarget, nil,
				armObject{"group": "[variables('group')]", "location": "[variables('location')]", "tags": "[variables('tags')]"}, prepare),
			armDeployment(deployment("state"), inGroup, []string{deploymentID("prepare", false)},
				armObject{"identity": "[variables('identity')]", "stateAccount": "[variables('setup').stateAccount]",
					"location": "[variables('location')]", "tags": "[variables('tags')]", "rights": "[variables('rights')]"}, state),
			armDeployment(deployment("register"), inTarget, []string{deploymentID("state", true)},
				armObject{"principalId": "[" + stateOutputs + ".principalId.value]"}, register),
			armDeployment(deployment("runner"), inGroup, []string{deploymentID("register", false)},
				armObject{
					"script": "[format('differently-{0}', take(variables('target').name, 40))]", "location": "[variables('location')]",
					"tags": "[variables('tags')]", "identityId": "[" + stateOutputs + ".identityId.value]",
					"clientId": "[" + stateOutputs + ".clientId.value]", "run": "[parameters('run')]",
					"setup": "[parameters('setup')]", "setupVersion": "[string(variables('setup').version)]",
					"cluster": "[variables('setup').file.cluster.name]",
					"release": "[variables('setup').release]", "sha256": "[variables('setup').sha256]",
				}, runner),
		},
		armObject{
			"cluster": armObject{"type": "object",
				"value": "[reference(" + strings.Trim(deploymentID("runner", true), "[]") + ", '2022-09-01').outputs.result.value]"},
			"connect": armObject{"type": "string",
				"value": "[format('az aks get-credentials --resource-group {0} --name {1} --subscription {2}', variables('group'), variables('setup').file.cluster.name, variables('account'))]"},
			"state": armObject{"type": "string",
				"value": "[format('https://{0}.blob.core.windows.net/tfstate/cluster/cluster.tfstate', variables('setup').stateAccount)]"},
			"rights": armObject{"type": "object", "value": "[variables('rights')]"},
		},
	)
	doc["variables"] = armObject{
		"setup":    "[json(parameters('setup'))]",
		"target":   "[first(variables('setup').file.targets)]",
		"account":  "[variables('target').account]",
		"group":    "[variables('target').resourceGroup]",
		"location": "[variables('target').location]",
		"identity": "[format('{0}-runner', variables('setup').file.cluster.name)]",
		"tags":     armObject{"managed-by": "differently", "differently-installation": "[variables('setup').file.installation]"},
		"rights":   armData(declared),
	}
	doc["metadata"] = armObject{"description": "Differently bootstrap for one Azure target: its resource group and state account, a runner identity limited to the resource group, and a deployment script that runs differently cloud apply for the target. See docs/architecture/install-from-a-browser.md in the Differently repository."}
	return doc
}
