package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// noClusterCloud answers the cloud's CLI for a target that has no cluster:
// signed in, and no cluster of the file's name.
func noClusterCloud(command string) (string, error) {
	switch {
	case strings.HasPrefix(command, "aws sts get-caller-identity"):
		return `{"Account":"123456789012","Arn":"arn:aws:iam::123456789012:user/operator"}`, nil
	case strings.HasPrefix(command, "aws eks describe-cluster "):
		return "", errors.New("An error occurred (ResourceNotFoundException) when calling the DescribeCluster operation: No cluster found for name: differently.")
	case command == "gcloud config get-value account":
		return "operator@example.test\n", nil
	case strings.HasPrefix(command, "gcloud container clusters describe "):
		return "", errors.New("ERROR: (gcloud.container.clusters.describe) ResponseError: code=404, message=Not found: cluster")
	case strings.HasPrefix(command, "az aks show "):
		return "", errors.New("(ResourceNotFound) The Resource 'Microsoft.ContainerService/managedClusters/differently' was not found.")
	}
	return "", fmt.Errorf("the fake cloud does not answer %q", command)
}

// A managed need of a stack on a container service joins the network the
// target's state recorded when cloud apply gave it no cluster: on AWS with
// the stack's own security group, which ECS gives to every task, and on
// Azure a MySQL server in the subnet the target delegates to it. Nothing
// asks the cloud for a cluster's network.
func TestAManagedNeedOnAContainerServiceJoinsTheTargetsNetwork(t *testing.T) {
	for _, tc := range []struct {
		platform      platform.Name
		cloud, target string
		network       string
		want, never   []string
		lines         []string
	}{
		{
			platform: platform.ECS, cloud: "aws", target: `{cloud: aws, account: "123456789012", location: eu-west-1}`,
			network: `{"vpc_id":"vpc-0target","private_subnets":["subnet-0two","subnet-0one"],"public_subnets":["subnet-0pub"]}`,
			want: []string{`vpc_id = "vpc-0target"`, `"subnet-0one"`, `"subnet-0two"`, `resource "aws_security_group" "differently_clients"`,
				`referenced_security_group_id = aws_security_group.differently_clients.id`, `output "stack_clients"`},
			never: []string{"subnet-0pub", "for_each = toset(", "cluster nodes"},
		},
		{
			platform: platform.CloudRun, cloud: "gcp", target: `{cloud: gcp, account: acme-prod-1234, location: europe-west1}`,
			network: `{"network":"projects/acme-prod-1234/global/networks/differently","subnetwork":"projects/acme-prod-1234/regions/europe-west1/subnetworks/differently","region":"europe-west1"}`,
			want:    []string{`"projects/acme-prod-1234/global/networks/differently"`},
			never:   []string{"differently_clients"},
		},
		{
			platform: platform.ContainerApps, cloud: "azure", target: `{cloud: azure, account: 00000000-0000-0000-0000-000000000000, location: westeurope, resourceGroup: differently}`,
			network: `{"network_id":"/subscriptions/0/resourceGroups/differently/providers/Microsoft.Network/virtualNetworks/differently",` +
				`"private_endpoint_subnet_id":"/subscriptions/0/resourceGroups/differently/providers/Microsoft.Network/virtualNetworks/differently/subnets/endpoints",` +
				`"container_apps_subnet_id":"/subscriptions/0/resourceGroups/differently/providers/Microsoft.Network/virtualNetworks/differently/subnets/container-apps",` +
				`"mysql_subnet_id":"/subscriptions/0/resourceGroups/differently/providers/Microsoft.Network/virtualNetworks/differently/subnets/mysql",` +
				`"private_dns_zones":{"privatelink.mysql.database.azure.com":"/subscriptions/0/resourceGroups/differently/providers/Microsoft.Network/privateDnsZones/privatelink.mysql.database.azure.com"}}`,
			want:  []string{`delegated_subnet_id`, `/subnets/mysql"`},
			never: []string{"differently_clients", "/subnets/container-apps"},
		},
	} {
		t.Run(string(tc.platform), func(t *testing.T) {
			f := newFakeCluster(t, "differently-prod")
			cloud := newFakeCloud(t, f)
			f.cloud = noClusterCloud
			cloud.cloud, cloud.bucket = tc.cloud, true
			cloud.cluster = `{"network":{"value":` + tc.network + `}}`
			file := filepath.Join(t.TempDir(), manifest.FileName)
			if err := os.WriteFile(file, []byte("version: 2\ninstallation: acme\ntargets:\n  prod: "+tc.target+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			m, err := manifest.Load(file)
			if err != nil {
				t.Fatal(err)
			}
			dep := &chart.Deployment{Profile: "evaluation", Namespace: "notes",
				Needs: []chart.NeedUse{{Name: "database", Type: "mysql", How: chart.Managed}}}
			n, err := readNeeds(t.Context(), m, file, "notes", "1.0.0", dep, chart.Stack{Target: "prod"}, tc.platform, nil)
			if err != nil {
				t.Fatal(err)
			}
			if n.clusterOut != nil {
				t.Errorf("a target without a cluster gave the updater a cluster: %+v", n.clusterOut)
			}
			planned := strings.Join(strings.Fields(cloud.planned), " ")
			for _, want := range tc.want {
				if !strings.Contains(planned, strings.Join(strings.Fields(want), " ")) {
					t.Errorf("the needs' files lack %s:\n%s", want, cloud.planned)
				}
			}
			for _, never := range tc.never {
				if strings.Contains(cloud.planned, never) {
					t.Errorf("the needs' files have %s", never)
				}
			}
			for _, line := range append(append([]string{}, cloud.ran...), f.ran...) {
				if strings.Contains(line, "describe-subnets") || strings.Contains(line, "describe-instances") || strings.Contains(line, "agentPoolProfiles") {
					t.Errorf("asked the cloud for a cluster's network: %s", line)
				}
			}
		})
	}
}

// A target without a cluster that cloud apply has not applied has no
// network for a need to join: the needs refuse, saying what creates it,
// and nothing is read from a cluster that is not there.
func TestAManagedNeedWithoutTheTargetsNetworkIsRefused(t *testing.T) {
	f := newFakeCluster(t, "differently-prod")
	cloud := newFakeCloud(t, f)
	f.cloud = noClusterCloud
	file := filepath.Join(t.TempDir(), manifest.FileName)
	if err := os.WriteFile(file, []byte("version: 2\ninstallation: acme\ntargets:\n  prod: {cloud: aws, account: \"123456789012\", location: eu-west-1}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	dep := &chart.Deployment{Profile: "evaluation", Namespace: "notes", Needs: []chart.NeedUse{{Name: "database", Type: "mysql", How: chart.Managed}}}
	_, err = readNeeds(t.Context(), m, file, "notes", "1.0.0", dep, chart.Stack{Target: "prod"}, platform.ECS, nil)
	if err == nil || !strings.Contains(err.Error(), "creates the target's network") || !strings.Contains(err.Error(), "two private subnets") {
		t.Errorf("err %v", err)
	}
	if cloud.did("describe-cluster") != 0 {
		t.Errorf("read a cluster's network: %v", cloud.ran)
	}
}
