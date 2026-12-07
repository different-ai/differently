package needs

import (
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/platform"
)

// onECS is a database and a cache of a stack on ECS, in a target's network
// with no cluster: no nodes, so no group to let in but the stack's own.
func onECS() Request {
	req := request()
	req.Platform = platform.ECS
	// The trial's smallest tier: cmd asks for managed needs, as a container
	// service runs no container beside the application.
	req.Profile = ProfileEvaluation
	req.Needs = map[string]Need{"database": {Type: "mysql", Version: "8.4", Provider: ProviderManaged}, "cache": {Type: "redis", Provider: ProviderManaged}}
	req.Network.ClientSecurityGroups = nil
	return req
}

// On ECS the needs make the stack's own security group, which the platform
// gives to every task, and each need lets in that group alone. Nothing of
// a cluster's nodes is in the files.
func TestOnECSTheNeedsLetInTheStacksOwnGroup(t *testing.T) {
	e := &Engine{CacheDir: t.TempDir()}
	_, files, err := e.Render(onECS())
	if err != nil {
		t.Fatal(err)
	}
	checkNeedsGolden(t, "mysql-redis-ecs", files)
	main := flat(files)
	for _, want := range []string{
		`resource "aws_security_group" "differently_clients"`,
		`name = "acme-prod-openwork-clients"`,
		`vpc_id = "vpc-0abc"`,
		`referenced_security_group_id = aws_security_group.differently_clients.id`,
		`description = "MySQL for openwork, from the stack's tasks only"`,
		`description = "Valkey for openwork, from the stack's tasks only"`,
		`output "stack_clients"`,
		`security_group_id = aws_security_group.differently_clients.id`,
		`output "stack_identity"`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("main.tf lacks %s", want)
		}
	}
	if n := strings.Count(main, `resource "aws_vpc_security_group_ingress_rule"`); n != 2 {
		t.Errorf("%d ingress rules, want one per need", n)
	}
	for _, never := range []string{"for_each = toset(", "cluster nodes", "sg-0"} {
		if strings.Contains(main, never) {
			t.Errorf("main.tf has %s", never)
		}
	}

	// Groups of a cluster's nodes are not let in on ECS.
	req := onECS()
	req.Network.ClientSecurityGroups = []string{"sg-0nodes"}
	_, _, err = (&Engine{CacheDir: t.TempDir()}).Render(req)
	refusal(t, err, "let in that group alone, not sg-0nodes")

	// Without the target's network there is nothing to join.
	req = onECS()
	req.Network = Network{}
	_, _, err = (&Engine{CacheDir: t.TempDir()}).Render(req)
	if r := refusal(t, err, "joins the target's VPC in two private subnets"); !strings.Contains(r.Fix, "creates the target's network") {
		t.Errorf("fix: %s", r.Fix)
	}

	// A bucket alone joins no network: no group.
	req = onECS()
	req.Needs = map[string]Need{"files": {Type: ObjectStorage, Provider: ProviderManaged}}
	_, files, err = (&Engine{CacheDir: t.TempDir()}).Render(req)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(files[mainFile]), clientsResource) {
		t.Error("a bucket alone made the stack a security group")
	}

	// On a cluster the nodes' groups are let in, as before.
	_, files, err = (&Engine{CacheDir: t.TempDir()}).Render(request())
	if err != nil {
		t.Fatal(err)
	}
	if main := flat(files); strings.Contains(main, clientsResource) || !strings.Contains(main, "for_each = toset([\"sg-0cluster\", \"sg-0nodes\"])") {
		t.Errorf("a cluster's rules changed:\n%s", main)
	}
}

// StackClients reads nothing where the needs make no group.
func TestStackClientsIsNothingWithoutAGroup(t *testing.T) {
	e := &Engine{CacheDir: t.TempDir()}
	for name, req := range map[string]Request{"cluster": request(), "cloud run": onPlatform(gcpRequest(), platform.CloudRun)} {
		if _, ok, err := e.StackClients(t.Context(), req); ok || err != nil {
			t.Errorf("%s: %v %v", name, ok, err)
		}
	}
}
