package needs

import (
	"context"
	"encoding/json"
	"fmt"
)

// The stack's clients. A database or cache on AWS lets in security groups,
// not addresses. On a cluster those are the groups the cluster's nodes carry
// (Network.ClientSecurityGroups). A container service has no nodes, so there
// the needs make one security group of the stack's own, which the platform
// gives to every task, and each need lets in that group alone. The group
// holds no rule: it only names the stack's tasks to the needs' rules, and
// the platform's own groups say what else the tasks may reach.
//
// Google Cloud and Azure reach a need through its endpoint in the network,
// which the whole network reaches, so they make nothing here.

// clientsResource is the stack's security group's Terraform name.
const clientsResource = "differently_clients"

// clientsOutput is the output that holds the stack's security group.
const clientsOutput = "stack_clients"

// joinsNetwork reports whether a need type gets an address in the target's
// network. A bucket is reached through the cloud's endpoint instead.
func joinsNetwork(needType string) bool {
	return needType != ObjectStorage
}

// ownsClients reports whether the needs make the stack's own security
// group: on AWS's container service, with a need that joins the network.
func ownsClients(req Request, res Resolution) bool {
	if !req.attaches() || req.Target.Cloud != "aws" {
		return false
	}
	for _, n := range res.Needs {
		if n.Provider == ProviderManaged && joinsNetwork(n.Type) {
			return true
		}
	}
	return false
}

// renderClients writes the stack's own security group and the output the
// platform reads it from.
func renderClients(w *hcl, req Request, res Resolution) {
	if !ownsClients(req, res) {
		return
	}
	w.blank()
	w.raw(fmt.Sprintf("# The stack's own security group: %s gives it to every task, and each need\n", req.Platform.Title()))
	w.raw("# above lets in this group alone. It holds no rule of its own.\n")
	w.open(fmt.Sprintf("resource \"aws_security_group\" %q", clientsResource))
	w.attr("name", nameWithin(req, "clients", 255))
	w.attr("description", shorten("The tasks of stack "+req.Stack+" on "+req.Target.Name+": what its databases and caches let in. Managed by differently.", 255))
	w.attr("vpc_id", req.Network.ID)
	w.close()
	w.blank()
	w.open(fmt.Sprintf("output %q", clientsOutput))
	w.raw(w.indent() + "value = {\n")
	w.raw(w.indent() + "  security_group_id = aws_security_group." + clientsResource + ".id\n")
	w.raw(w.indent() + "}\n")
	w.close()
}

// renderClientRule lets the stack's clients in on a need's port: the
// stack's own group on a container service, else one rule per group the
// cluster's nodes carry. group is the need's security group's Terraform
// address.
func renderClientRule(w *hcl, c renderContext, group string, port int) {
	w.open(fmt.Sprintf("resource \"aws_vpc_security_group_ingress_rule\" %q", c.role))
	if c.req.attaches() {
		w.attr("security_group_id", expr(group+".id"))
		w.attr("referenced_security_group_id", expr("aws_security_group."+clientsResource+".id"))
	} else {
		w.attr("for_each", expr("toset("+w.value(c.req.Network.ClientSecurityGroups)+")"))
		w.blank()
		w.attr("security_group_id", expr(group+".id"))
		w.attr("referenced_security_group_id", expr("each.value"))
	}
	w.attr("ip_protocol", "tcp")
	w.attr("from_port", port)
	w.attr("to_port", port)
	w.close()
}

// clientsWords is who a need on AWS lets in, for its security group's
// description.
func clientsWords(req Request) string {
	if req.attaches() {
		return "from the stack's tasks only"
	}
	return "from the cluster nodes only"
}

// StackClients reads the stack's own security group, which a container
// service gives to every task, from the needs' state; ok is false when the
// needs make none: a cluster, a cloud whose needs are reached through the
// network, or no need that joins it. It needs the tool and a state an apply
// has written, and changes nothing.
func (e *Engine) StackClients(ctx context.Context, req Request) (group string, ok bool, err error) {
	res, err := e.Resolve(req)
	if err != nil {
		return "", false, err
	}
	if !ownsClients(req, res) {
		return "", false, nil
	}
	var outputs map[string]json.RawMessage
	if e.InCluster {
		outputs, err = e.readStateOutputs(ctx, req)
	} else {
		outputs, err = e.outputsOf(ctx, req, e.dir(req), func() (map[string][]byte, error) {
			_, files, err := e.render(req, res)
			return files, err
		})
	}
	if err != nil {
		return "", false, err
	}
	raw, there := outputs[clientsOutput]
	if !there {
		return "", false, refuse("Run `differently apply` first.", "The security group of stack %s on %s has not been made yet.", req.Stack, req.Target.Name)
	}
	var out struct {
		SecurityGroupID string `json:"security_group_id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.SecurityGroupID == "" {
		return "", false, fmt.Errorf("the %s output of stack %s on %s does not name a security group", clientsOutput, req.Stack, req.Target.Name)
	}
	return out.SecurityGroupID, true, nil
}

// MakesStackClients is the name of the stack's own security group when the
// plan creates it, and "" when it does not.
func (p Plan) MakesStackClients(req Request) string {
	for _, c := range p.Changes {
		if c.Address == "aws_security_group."+clientsResource && c.Action == ActionCreate {
			return nameWithin(req, "clients", 255)
		}
	}
	return ""
}
