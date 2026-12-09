package ecs

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/different-ai/differently/internal/tfrun"
)

// labels are the ownership tags every resource carries, the ones
// `differently cloud inventory` finds.
func (r *renderer) labels() map[string]string {
	return map[string]string{
		"managed-by":               "differently",
		"differently-installation": r.in.Installation,
		"differently-stack":        r.in.Stack,
	}
}

// head writes the terraform and provider blocks and the tool's variable.
func head(w *hcl, in Input, what string, tags map[string]string) {
	w.raw(generatedHeader)
	w.raw(fmt.Sprintf("# %s of stack %s of installation %s on target %s.\n\n", what, in.Stack, in.Installation, in.Target.Name))
	w.open("terraform")
	w.attr("required_version", ">= "+tfrun.ToolFloor)
	w.open("required_providers")
	w.raw(w.indent() + `aws = { source = "hashicorp/aws", version = ` + quote(awsProvider) + " }\n")
	w.close()
	// The bucket, key and region come from backend.hcl at init.
	w.raw(w.indent() + "backend \"s3\" {}\n")
	w.close()
	w.blank()
	w.open(`provider "aws"`)
	w.attr("region", in.Target.Region)
	// A sign-in to another account is refused before anything is planned.
	w.attr("allowed_account_ids", []string{in.Target.Account})
	w.open("default_tags")
	w.attr("tags", tags)
	w.close()
	w.close()
	w.blank()
	// Which tool wrote this state. Read back before every plan: the other
	// tool is refused, because the two no longer share a state format.
	w.open(`variable "differently_tool"`)
	w.attr("type", expr("string"))
	w.close()
	w.blank()
	w.open(`output "differently_tool"`)
	w.attr("value", expr("var.differently_tool"))
	w.close()
	w.blank()
}

// RenderBase writes the stack's first configuration, applied before its
// needs: the group its tasks carry, which the needs let in, and an ACM
// certificate per host, validated by DNS. Its outputs give the group and
// each certificate's ARN and the record that validates it.
func RenderBase(in Input, hosts []string) (map[string][]byte, error) {
	w := &hcl{}
	prefix := in.Installation + "-" + in.Target.Name + "-" + in.Stack
	tags := map[string]string{"managed-by": "differently", "differently-installation": in.Installation, "differently-stack": in.Stack}
	head(w, in, "The security group and certificates", tags)
	w.comment("The tasks' group: they reach each other, and anything outside. The stack's")
	w.comment("needs let it in on their ports.")
	w.open(`resource "aws_security_group" "tasks"`)
	w.attr("name", shorten(prefix+"-tasks", 255))
	w.attr("description", "The tasks of stack "+in.Stack)
	w.attr("vpc_id", in.Network.VPC)
	w.close()
	w.blank()
	w.open(`resource "aws_vpc_security_group_ingress_rule" "tasks_from_tasks"`)
	w.attr("security_group_id", expr("aws_security_group.tasks.id"))
	w.attr("referenced_security_group_id", expr("aws_security_group.tasks.id"))
	w.attr("ip_protocol", "-1")
	w.attr("description", "The stack's tasks call each other")
	w.close()
	w.blank()
	w.open(`resource "aws_vpc_security_group_egress_rule" "tasks_out"`)
	w.attr("security_group_id", expr("aws_security_group.tasks.id"))
	w.attr("cidr_ipv4", "0.0.0.0/0")
	w.attr("ip_protocol", "-1")
	w.attr("description", "Images, secrets, logs and the needs")
	w.close()
	w.blank()
	out := object{}
	for _, h := range hosts {
		key := label(h)
		w.open(fmt.Sprintf("resource \"aws_acm_certificate\" %q", key))
		w.attr("domain_name", h)
		w.attr("validation_method", "DNS")
		w.attr("key_algorithm", "RSA_2048")
		// A new certificate is issued and in use before the old one goes.
		w.open("lifecycle")
		w.attr("create_before_destroy", true)
		w.close()
		w.close()
		w.blank()
		out[h] = object{
			"arn":        expr(fmt.Sprintf("aws_acm_certificate.%s.arn", key)),
			"validation": expr(fmt.Sprintf("[for o in aws_acm_certificate.%s.domain_validation_options : { name = o.resource_record_name, type = o.resource_record_type, value = o.resource_record_value }]", key)),
		}
	}
	w.open(`output "security_group"`)
	w.attr("value", expr("aws_security_group.tasks.id"))
	w.close()
	w.blank()
	w.comment("Each host's certificate and the DNS record that validates it.")
	w.open(`output "certificates"`)
	w.attr("value", out)
	w.close()
	backend, err := backendFor(in, BaseKey(in.Stack))
	if err != nil {
		return nil, err
	}
	return map[string][]byte{tfrun.MainFile: []byte(w.String()), tfrun.BackendFile: backend}, nil
}

// HasLoadBalancer says the stack has a load balancer of its own: it has
// hosts, and the target names no listener for them.
func HasLoadBalancer(in Input, hosts []string) bool {
	return len(hosts) > 0 && in.Existing.Listener == ""
}

// RenderLoadBalancer writes the configuration of the stack's own
// Application Load Balancer, applied after the base and before apply waits
// for the certificates: the load balancer, in the public subnets, and its
// group, open on 443 and 80. It has no listener, so it answers nothing,
// and its group sends nowhere: the stack's configuration adds the HTTPS
// listener once each certificate is issued, and what the load balancer
// sends to the tasks. Its outputs give its address before then, which DNS
// is pointed at with the validation records.
//
// With no host, or on a listener the target names, the configuration
// holds nothing: applied over a load balancer made before, it takes it
// away.
func RenderLoadBalancer(in Input, hosts []string) (map[string][]byte, error) {
	w := &hcl{}
	prefix := in.Installation + "-" + in.Target.Name + "-" + in.Stack
	tags := map[string]string{"managed-by": "differently", "differently-installation": in.Installation, "differently-stack": in.Stack}
	head(w, in, "The load balancer", tags)
	if HasLoadBalancer(in, hosts) {
		if len(in.Network.PublicSubnets) < 2 {
			return nil, &Refusal{Reasons: []string{"the stack has hosts and the target's network has no public subnets in two zones for its load balancer"}}
		}
		w.comment("The load balancer of " + strings.Join(hosts, ", ") + ". It has no listener until each")
		w.comment("host's certificate is issued: the stack's configuration adds them.")
		w.open(`resource "aws_security_group" "lb"`)
		w.attr("name", shorten(prefix+"-lb", 255))
		w.attr("description", "The load balancer of stack "+in.Stack)
		w.attr("vpc_id", in.Network.VPC)
		w.close()
		w.blank()
		for _, p := range []struct {
			key, cidr string
			port      int
		}{{"https_ipv4", "0.0.0.0/0", 443}, {"https_ipv6", "::/0", 443}, {"http_ipv4", "0.0.0.0/0", 80}, {"http_ipv6", "::/0", 80}} {
			w.open(fmt.Sprintf("resource \"aws_vpc_security_group_ingress_rule\" \"lb_%s\"", p.key))
			w.attr("security_group_id", expr("aws_security_group.lb.id"))
			if strings.Contains(p.cidr, ":") {
				w.attr("cidr_ipv6", p.cidr)
			} else {
				w.attr("cidr_ipv4", p.cidr)
			}
			w.attr("ip_protocol", "tcp")
			w.attr("from_port", p.port)
			w.attr("to_port", p.port)
			w.close()
			w.blank()
		}
		w.open(`resource "aws_lb" "stack"`)
		w.attr("name", shorten(prefix, 32))
		w.attr("load_balancer_type", "application")
		w.attr("internal", false)
		w.attr("subnets", in.Network.PublicSubnets)
		w.attr("security_groups", expr("[aws_security_group.lb.id]"))
		w.attr("drop_invalid_header_fields", true)
		w.close()
		w.blank()
		w.comment("The load balancer the listeners go on, its group, and the address each host's")
		w.comment("DNS record points at.")
		w.open(`output "load_balancer"`)
		w.attr("value", object{"arn": expr("aws_lb.stack.arn"), "security_group": expr("aws_security_group.lb.id"),
			"dns_name": expr("aws_lb.stack.dns_name"), "zone_id": expr("aws_lb.stack.zone_id")})
		w.close()
	} else {
		w.comment("No load balancer of the stack's own: it has no host, or its rules go on a")
		w.comment("listener the target names.")
	}
	backend, err := backendFor(in, LoadBalancerKey(in.Stack))
	if err != nil {
		return nil, err
	}
	return map[string][]byte{tfrun.MainFile: []byte(strings.TrimRight(w.String(), "\n") + "\n"), tfrun.BackendFile: backend}, nil
}

// main is the stack's configuration.
// taskGroups are the security groups every task carries: the stack's own,
// and the one its needs let in when they made one.
func (r *renderer) taskGroups() expr {
	if r.in.Network.ClientsSecurityGroup == "" {
		return expr("[local.tasks]")
	}
	return expr("[local.tasks, local.clients]")
}

func (r *renderer) main() string {
	in := r.in
	w := &hcl{}
	head(w, in, "Amazon ECS on AWS Fargate", r.labels())

	w.open(`variable "serving"`)
	w.attr("description", "The task definition each service and schedule runs, by key. Differently gives the revisions they run now while the new ones are registered and the migration runs, then the new ones. One that is not here is not created yet.")
	w.attr("type", expr("map(string)"))
	w.attr("default", object{})
	w.close()
	w.blank()

	w.raw("data \"aws_partition\" \"current\" {}\n\n")
	w.comment("The ECS cluster the services run in. It is the target's, or the customer's, and")
	w.comment("this configuration never changes it.")
	w.open(`data "aws_ecs_cluster" "stacks"`)
	w.attr("cluster_name", in.Existing.Cluster)
	w.close()
	w.blank()

	w.open("locals")
	w.attr("subnets", in.Network.PrivateSubnets)
	w.comment("The stack's group, from its base configuration: its load balancer, its other")
	w.comment("tasks and its volumes let it in.")
	w.attr("tasks", in.Network.TasksSecurityGroup)
	if in.Network.ClientsSecurityGroup != "" {
		w.comment("The group the stack's needs made: its databases and caches let in this group alone.")
		w.attr("clients", in.Network.ClientsSecurityGroup)
	}
	w.close()
	w.blank()

	r.renderBasics(w)
	r.renderNetwork(w)
	if len(r.routes) > 0 {
		r.renderLoadBalancer(w)
	}
	if r.volume != nil {
		r.renderVolume(w)
	}
	for _, key := range r.order {
		r.renderTask(w, r.tasks[key])
	}
	for _, s := range r.t.Services {
		r.renderService(w, s)
	}
	if len(r.t.Schedules) > 0 {
		r.renderSchedules(w)
	}
	r.renderOutputs(w)
	return strings.TrimRight(w.String(), "\n") + "\n"
}

// trust is an IAM role's trust policy for one AWS service, held to this
// account.
func (r *renderer) trust(service string) expr {
	return expr(fmt.Sprintf(`jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = %q }
      Action    = "sts:AssumeRole"
      Condition = { StringEquals = { "aws:SourceAccount" = %q } }
    }]
  })`, service, r.in.Target.Account))
}

func (r *renderer) renderBasics(w *hcl) {
	in := r.in
	w.comment("The services' logs.")
	w.open(`resource "aws_cloudwatch_log_group" "stack"`)
	w.attr("name", "/differently/"+in.Installation+"/"+in.Target.Name+"/"+in.Stack)
	w.attr("retention_in_days", logDays)
	w.close()
	w.blank()

	w.comment("The stack's secret: a JSON object with a key per Secret and key, SECRET/KEY.")
	w.comment("It holds no value here: differently apply writes them with the AWS CLI from a")
	w.comment("file only it can read, so no value is ever in this state.")
	w.open(`resource "aws_secretsmanager_secret" "stack"`)
	w.attr("name", "differently/"+in.Installation+"/"+in.Target.Name+"/"+in.Stack)
	w.attr("description", "The secrets of stack "+in.Stack+", written by differently apply.")
	w.attr("recovery_window_in_days", 7)
	w.close()
	w.blank()
	secrets := []string{"aws_secretsmanager_secret.stack.arn"}
	if in.PullSecret != "" {
		w.comment("The registry's sign-in, as ECS reads it for a private image: username and password.")
		w.open(`resource "aws_secretsmanager_secret" "registry"`)
		w.attr("name", "differently/"+in.Installation+"/"+in.Target.Name+"/"+in.Stack+"/registry")
		w.attr("description", "The registry sign-in of stack "+in.Stack+", written by differently apply.")
		w.attr("recovery_window_in_days", 7)
		w.close()
		w.blank()
		secrets = append(secrets, "aws_secretsmanager_secret.registry.arn")
	}
	if r.removed {
		return
	}

	w.comment("What ECS does before a container starts: pull its image, read the stack's")
	w.comment("secrets and write its logs. Nothing else.")
	w.open(`resource "aws_iam_role" "execution"`)
	w.attr("name", shorten(r.prefix+"-execution", 64))
	w.attr("assume_role_policy", r.trust("ecs-tasks.amazonaws.com"))
	w.close()
	w.blank()
	w.open(`resource "aws_iam_role_policy_attachment" "execution"`)
	w.attr("role", expr("aws_iam_role.execution.name"))
	w.attr("policy_arn", expr(`"arn:${data.aws_partition.current.partition}:iam::aws:policy/service-role/AmazonECSTaskExecutionRolePolicy"`))
	w.close()
	w.blank()
	w.open(`resource "aws_iam_role_policy" "execution_secrets"`)
	w.attr("name", "read-the-stack-secrets")
	w.attr("role", expr("aws_iam_role.execution.id"))
	w.attr("policy", expr(fmt.Sprintf(`jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = ["secretsmanager:GetSecretValue"]
      Resource = [%s]
    }]
  })`, strings.Join(secrets, ", "))))
	w.close()
	w.blank()

	w.comment("Service Connect: each Service's name, short name included, reaches its service.")
	w.open(`resource "aws_service_discovery_http_namespace" "stack"`)
	w.attr("name", shorten(r.prefix, 1024))
	w.attr("description", "The Service names of stack "+in.Stack+".")
	w.close()
	w.blank()
}

func (r *renderer) renderNetwork(w *hcl) {
	in := r.in
	if len(r.routes) == 0 {
		return
	}
	lbGroups := map[string]string{}
	if in.Existing.Listener == "" {
		lbGroups["lb"] = quote(in.LoadBalancer.SecurityGroup)
	} else {
		for _, g := range in.Existing.LoadBalancerSecurityGroups {
			lbGroups[label(g)] = quote(g)
		}
	}
	ports := map[int]bool{}
	for _, g := range r.groups {
		ports[g.Port] = true
	}
	for _, gk := range sortedKeys(lbGroups) {
		for _, p := range sortedInts(ports) {
			w.open(fmt.Sprintf("resource \"aws_vpc_security_group_ingress_rule\" \"tasks_from_%s_%d\"", gk, p))
			w.attr("security_group_id", expr("local.tasks"))
			w.attr("referenced_security_group_id", expr(lbGroups[gk]))
			w.attr("ip_protocol", "tcp")
			w.attr("from_port", p)
			w.attr("to_port", p)
			w.attr("description", "The load balancer sends to port "+strconv.Itoa(p))
			w.close()
			w.blank()
		}
	}
}

func sortedInts(m map[int]bool) []int {
	var out []int
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

func (r *renderer) renderLoadBalancer(w *hcl) {
	in := r.in
	listener := quote(in.Existing.Listener)
	if in.Existing.Listener == "" {
		listener = "aws_lb_listener.https.arn"
		w.comment("The stack's load balancer, from its own configuration: every host of the stack,")
		w.comment("on HTTPS. It sends to the tasks alone.")
		w.open(`resource "aws_vpc_security_group_egress_rule" "lb_to_tasks"`)
		w.attr("security_group_id", in.LoadBalancer.SecurityGroup)
		w.attr("referenced_security_group_id", expr("local.tasks"))
		w.attr("ip_protocol", "-1")
		w.close()
		w.blank()
		first := r.t.Hosts[0]
		w.open(`resource "aws_lb_listener" "https"`)
		w.attr("load_balancer_arn", in.LoadBalancer.ARN)
		w.attr("port", 443)
		w.attr("protocol", "HTTPS")
		w.attr("ssl_policy", "ELBSecurityPolicy-TLS13-1-2-2021-06")
		w.attr("certificate_arn", in.Certificates[first])
		w.open("default_action")
		w.attr("type", "fixed-response")
		w.open("fixed_response")
		w.attr("content_type", "text/plain")
		w.attr("status_code", "404")
		w.attr("message_body", "Not found")
		w.close()
		w.close()
		w.close()
		w.blank()
		w.open(`resource "aws_lb_listener" "http"`)
		w.attr("load_balancer_arn", in.LoadBalancer.ARN)
		w.attr("port", 80)
		w.attr("protocol", "HTTP")
		w.open("default_action")
		w.attr("type", "redirect")
		w.open("redirect")
		w.attr("port", "443")
		w.attr("protocol", "HTTPS")
		w.attr("status_code", "HTTP_301")
		w.close()
		w.close()
		w.close()
		w.blank()
	} else {
		w.comment("The customer's load balancer and listener: this configuration adds the stack's")
		w.comment("certificates, target groups and rules to it, at priorities no other rule holds,")
		w.comment("and changes nothing that was there.")
	}
	for _, h := range r.t.Hosts {
		if in.Existing.Listener == "" && h == r.t.Hosts[0] {
			continue
		}
		w.open(fmt.Sprintf("resource \"aws_lb_listener_certificate\" %q", label(h)))
		w.attr("listener_arn", expr(listener))
		w.attr("certificate_arn", in.Certificates[h])
		w.close()
		w.blank()
	}
	for _, key := range sortedKeys(r.groups) {
		g := r.groups[key]
		w.open(fmt.Sprintf("resource \"aws_lb_target_group\" %q", key))
		w.attr("name", g.Name)
		w.attr("port", g.Port)
		w.attr("protocol", "HTTP")
		w.attr("target_type", "ip")
		w.attr("vpc_id", in.Network.VPC)
		w.attr("deregistration_delay", 30)
		w.open("health_check")
		w.attr("enabled", true)
		w.attr("port", "traffic-port")
		if c := g.Check; c != nil {
			w.attr("protocol", c.Scheme)
			w.attr("path", c.Path)
			w.attr("matcher", "200-399")
			interval := clamp(c.PeriodSeconds, 5, 300)
			w.attr("interval", interval)
			w.attr("timeout", clamp(min(c.TimeoutSeconds, interval-1), 2, 120))
			w.attr("healthy_threshold", 2)
			w.attr("unhealthy_threshold", clamp(c.FailureThreshold, 2, 10))
		} else {
			// No HTTP probe: any answer means the container is up.
			w.attr("protocol", "HTTP")
			w.attr("path", "/")
			w.attr("matcher", "200-499")
		}
		w.close()
		w.close()
		w.blank()
	}
	for _, rt := range r.routes {
		w.open(fmt.Sprintf("resource \"aws_lb_listener_rule\" %q", rt.Key))
		w.attr("listener_arn", expr(listener))
		w.attr("priority", rt.Priority)
		w.open("action")
		w.attr("type", "forward")
		w.attr("target_group_arn", expr("aws_lb_target_group."+rt.Group+".arn"))
		w.close()
		w.open("condition")
		w.open("host_header")
		w.attr("values", []string{rt.Host})
		w.close()
		w.close()
		if patterns := pathPatterns(rt.Match, rt.Exact); patterns != nil {
			w.open("condition")
			w.open("path_pattern")
			w.attr("values", patterns)
			w.close()
			w.close()
		}
		w.close()
		w.blank()
	}
}

// pathPatterns are the load balancer's patterns for an Ingress path: an
// exact one alone; a prefix and what is under it; none for the whole host.
func pathPatterns(path string, exact bool) []string {
	switch {
	case exact:
		return []string{path}
	case path == "/":
		return nil
	}
	return []string{path, path + "/*"}
}

func (r *renderer) renderVolume(w *hcl) {
	in := r.in
	days := in.backupDays()
	backups := fmt.Sprintf("AWS Backup copies it daily and keeps %d days.", days)
	if days == 0 {
		backups = "It is not backed up (storage.backupDays: 0)."
	}
	if r.removed {
		w.comment("The stack's volume, kept with its backups after the stack was removed: a new")
		w.comment("installation of the stack finds its data here. " + backups)
	} else {
		w.comment(fmt.Sprintf("PersistentVolumeClaim %s: EFS, encrypted, reached only over TLS through its", r.volume.Name))
		w.comment("mount targets, from the stack's tasks. " + backups)
	}
	w.open(`resource "aws_efs_file_system" "data"`)
	w.attr("creation_token", shorten(r.prefix+"-data", 64))
	w.attr("encrypted", true)
	w.attr("performance_mode", "generalPurpose")
	w.attr("throughput_mode", "elastic")
	w.attr("tags", map[string]string{"Name": shorten(r.prefix+"-data", 255)})
	w.close()
	w.blank()
	if !r.removed {
		r.renderMounts(w)
	}
	w.open(`resource "aws_efs_file_system_policy" "data"`)
	w.attr("file_system_id", expr("aws_efs_file_system.data.id"))
	w.attr("policy", expr(`jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { AWS = "*" }
      Action    = ["elasticfilesystem:ClientMount", "elasticfilesystem:ClientWrite", "elasticfilesystem:ClientRootAccess"]
      Resource  = aws_efs_file_system.data.arn
      Condition = {
        Bool = {
          "aws:SecureTransport"                      = "true"
          "elasticfilesystem:AccessedViaMountTarget" = "true"
        }
      }
    }]
  })`))
	w.close()
	w.blank()
	// The vault stays when backups are turned off: the copies already in
	// it are kept until they expire, and AWS refuses to delete a vault
	// that holds any.
	w.open(`resource "aws_backup_vault" "data"`)
	w.attr("name", shorten(r.prefix+"-data", 50))
	w.close()
	w.blank()
	if days == 0 {
		return
	}
	w.open(`resource "aws_backup_plan" "data"`)
	w.attr("name", shorten(r.prefix+"-data", 50))
	w.open("rule")
	w.attr("rule_name", "daily")
	w.attr("target_vault_name", expr("aws_backup_vault.data.name"))
	w.attr("schedule", "cron(0 5 ? * * *)")
	w.open("lifecycle")
	w.attr("delete_after", days)
	w.close()
	w.close()
	w.close()
	w.blank()
	w.open(`resource "aws_iam_role" "backup"`)
	w.attr("name", shorten(r.prefix+"-backup", 64))
	w.attr("assume_role_policy", r.trust("backup.amazonaws.com"))
	w.close()
	w.blank()
	w.open(`resource "aws_iam_role_policy_attachment" "backup"`)
	w.attr("role", expr("aws_iam_role.backup.name"))
	w.attr("policy_arn", expr(`"arn:${data.aws_partition.current.partition}:iam::aws:policy/service-role/AWSBackupServiceRolePolicyForBackup"`))
	w.close()
	w.blank()
	w.open(`resource "aws_backup_selection" "data"`)
	w.attr("name", "volume")
	w.attr("plan_id", expr("aws_backup_plan.data.id"))
	w.attr("iam_role_arn", expr("aws_iam_role.backup.arn"))
	w.attr("resources", expr("[aws_efs_file_system.data.arn]"))
	w.close()
	w.blank()
}

// renderMounts writes the volume's mount targets and the group that lets
// the stack's tasks reach them.
func (r *renderer) renderMounts(w *hcl) {
	in := r.in
	w.open(`resource "aws_security_group" "data"`)
	w.attr("name", shorten(r.prefix+"-data", 255))
	w.attr("description", "The volume of stack "+in.Stack)
	w.attr("vpc_id", in.Network.VPC)
	w.close()
	w.blank()
	w.open(`resource "aws_vpc_security_group_ingress_rule" "data_from_tasks"`)
	w.attr("security_group_id", expr("aws_security_group.data.id"))
	w.attr("referenced_security_group_id", expr("local.tasks"))
	w.attr("ip_protocol", "tcp")
	w.attr("from_port", 2049)
	w.attr("to_port", 2049)
	w.attr("description", "NFS from the stack's tasks")
	w.close()
	w.blank()
	w.comment("One mount target per zone.")
	w.open(`resource "aws_efs_mount_target" "data"`)
	w.attr("for_each", expr("toset("+value2(r.mountSubnets(), w.depth)+")"))
	w.attr("file_system_id", expr("aws_efs_file_system.data.id"))
	w.attr("subnet_id", expr("each.value"))
	w.attr("security_groups", expr("[aws_security_group.data.id]"))
	w.close()
	w.blank()
}

// mountSubnets are the private subnets EFS gets a mount target in: one per
// zone when the zones are known, every one otherwise.
func (r *renderer) mountSubnets() []string {
	n := r.in.Network
	if len(n.Zones) == 0 {
		return n.PrivateSubnets
	}
	seen := map[string]bool{}
	var out []string
	for _, s := range n.PrivateSubnets {
		if z := n.Zones[s]; z == "" || !seen[z] {
			seen[z] = true
			out = append(out, s)
		}
	}
	return out
}

func (r *renderer) renderTask(w *hcl, t *taskDef) {
	in := r.in
	w.comment(fmt.Sprintf("%s: %s vCPU and %d MiB, Fargate's size for what it asks.", t.Workload, vcpu(t.CPU), t.Memory))
	w.open(fmt.Sprintf("resource \"aws_ecs_task_definition\" %q", t.Key))
	w.attr("family", t.Family)
	w.attr("requires_compatibilities", []string{"FARGATE"})
	w.attr("network_mode", "awsvpc")
	w.attr("cpu", strconv.Itoa(t.CPU))
	w.attr("memory", strconv.Itoa(t.Memory))
	w.attr("execution_role_arn", expr("aws_iam_role.execution.arn"))
	if in.TaskRole != "" {
		w.comment("The stack's identity: what its needs grant to.")
		w.attr("task_role_arn", in.TaskRole)
	}
	w.comment("The revision a service runs now stays while the new one is registered.")
	w.attr("skip_destroy", true)
	arch := in.Architecture
	if arch == "" {
		arch = "X86_64"
	}
	w.open("runtime_platform")
	w.attr("operating_system_family", "LINUX")
	w.attr("cpu_architecture", arch)
	w.close()
	var defs list
	for _, c := range t.containers {
		defs = append(defs, r.definition(t, c))
	}
	w.attr("container_definitions", expr("jsonencode("+value2(defs, w.depth)+")"))
	for _, v := range t.volumes {
		w.open("volume")
		w.attr("name", v)
		if v == "data" {
			w.open("efs_volume_configuration")
			w.attr("file_system_id", expr("aws_efs_file_system.data.id"))
			w.attr("transit_encryption", "ENABLED")
			w.close()
		}
		w.close()
	}
	if contains(t.volumes, "data") {
		w.attr("depends_on", expr("[aws_efs_mount_target.data]"))
	}
	w.close()
	w.blank()
}

func vcpu(units int) string {
	return strings.TrimSuffix(strings.TrimRight(strconv.FormatFloat(float64(units)/1024, 'f', 2, 64), "0"), ".")
}

func (r *renderer) renderService(w *hcl, s Service) {
	t := r.tasks[s.Task.Key]
	present := fmt.Sprintf("contains(keys(var.serving), %q) ? 1 : 0", s.Key)
	w.comment(fmt.Sprintf("%s: created when it first has a task definition to run.", s.Workload))
	w.open(fmt.Sprintf("resource \"aws_ecs_service\" %q", s.Key))
	w.attr("count", expr(present))
	w.attr("name", s.Name)
	w.attr("cluster", expr("data.aws_ecs_cluster.stacks.arn"))
	w.attr("task_definition", expr(fmt.Sprintf("var.serving[%q]", s.Key)))
	w.attr("desired_count", s.Desired)
	w.attr("launch_type", "FARGATE")
	w.attr("platform_version", "LATEST")
	w.attr("propagate_tags", "SERVICE")
	w.attr("enable_ecs_managed_tags", true)
	if s.Recreate {
		// strategy: Recreate. The tasks stop before the new ones start, so
		// the old and the new never run together: downtime, which diff
		// says and a person accepts.
		w.attr("deployment_minimum_healthy_percent", 0)
		w.attr("deployment_maximum_percent", 100)
	} else {
		w.attr("deployment_minimum_healthy_percent", 100)
		w.attr("deployment_maximum_percent", 200)
	}
	w.attr("wait_for_steady_state", false)
	var lbs []*group
	for _, key := range sortedKeys(r.groups) {
		if g := r.groups[key]; g.Workload == s.Workload {
			lbs = append(lbs, g)
		}
	}
	if len(lbs) > 0 {
		grace := 60
		for _, c := range t.containers {
			if c.public {
				grace = max(grace, c.startPeriod())
			}
		}
		w.attr("health_check_grace_period_seconds", grace)
	}
	w.open("network_configuration")
	w.attr("subnets", expr("local.subnets"))
	w.attr("security_groups", r.taskGroups())
	w.attr("assign_public_ip", false)
	w.close()
	w.comment("A deployment that does not become healthy stops. It goes back to the version")
	if r.in.Reversible {
		w.comment("before it on its own: the chart has no migration, or says it can be undone.")
	} else {
		w.comment("before it only when the chart has no migration or says it can be undone, and this one's cannot.")
	}
	w.open("deployment_circuit_breaker")
	w.attr("enable", true)
	w.attr("rollback", r.in.Reversible)
	w.close()
	for _, g := range lbs {
		w.open("load_balancer")
		w.attr("target_group_arn", expr("aws_lb_target_group."+g.Key+".arn"))
		w.attr("container_name", g.Container)
		w.attr("container_port", g.Port)
		w.close()
	}
	w.open("service_connect_configuration")
	w.attr("enabled", true)
	w.attr("namespace", expr("aws_service_discovery_http_namespace.stack.arn"))
	for _, c := range t.containers {
		for i, cn := range c.connect {
			w.open("service")
			w.attr("port_name", c.portName(cn.containerPort))
			name := cn.name
			if i > 0 {
				name = shorten(cn.name+"-"+strconv.Itoa(cn.port), 64)
			}
			w.attr("discovery_name", name)
			w.open("client_alias")
			w.attr("port", cn.port)
			w.attr("dns_name", cn.name)
			w.close()
			w.close()
		}
	}
	w.close()
	if s.Scale != nil {
		w.open("lifecycle")
		w.comment("Application Auto Scaling sets the count between the minimum and the maximum.")
		w.attr("ignore_changes", expr("[desired_count]"))
		w.close()
	}
	var deps []string
	for _, rt := range r.routes {
		for _, g := range lbs {
			if rt.Group == g.Key {
				deps = append(deps, "aws_lb_listener_rule."+rt.Key)
			}
		}
	}
	if len(deps) > 0 {
		w.attr("depends_on", expr("["+strings.Join(deps, ", ")+"]"))
	}
	w.close()
	w.blank()
	if a := s.Scale; a != nil {
		w.comment(fmt.Sprintf("HorizontalPodAutoscaler: %d to %d tasks, keeping the average CPU near %d%%.", a.Min, a.Max, a.CPU))
		w.open(fmt.Sprintf("resource \"aws_appautoscaling_target\" %q", s.Key))
		w.attr("count", expr(fmt.Sprintf("length(aws_ecs_service.%s)", s.Key)))
		w.attr("service_namespace", "ecs")
		w.attr("scalable_dimension", "ecs:service:DesiredCount")
		w.attr("resource_id", expr(fmt.Sprintf(`"service/${data.aws_ecs_cluster.stacks.cluster_name}/${aws_ecs_service.%s[0].name}"`, s.Key)))
		w.attr("min_capacity", a.Min)
		w.attr("max_capacity", a.Max)
		w.close()
		w.blank()
		w.open(fmt.Sprintf("resource \"aws_appautoscaling_policy\" %q", s.Key))
		w.attr("count", expr(fmt.Sprintf("length(aws_appautoscaling_target.%s)", s.Key)))
		w.attr("name", shorten(s.Name+"-cpu", 255))
		w.attr("policy_type", "TargetTrackingScaling")
		w.attr("service_namespace", expr(fmt.Sprintf("aws_appautoscaling_target.%s[0].service_namespace", s.Key)))
		w.attr("resource_id", expr(fmt.Sprintf("aws_appautoscaling_target.%s[0].resource_id", s.Key)))
		w.attr("scalable_dimension", expr(fmt.Sprintf("aws_appautoscaling_target.%s[0].scalable_dimension", s.Key)))
		w.open("target_tracking_scaling_policy_configuration")
		w.attr("target_value", a.CPU)
		w.attr("scale_in_cooldown", 300)
		w.attr("scale_out_cooldown", 60)
		w.open("predefined_metric_specification")
		w.attr("predefined_metric_type", "ECSServiceAverageCPUUtilization")
		w.close()
		w.close()
		w.close()
		w.blank()
	}
}

func (r *renderer) renderSchedules(w *hcl) {
	in := r.in
	w.comment("What starts the schedules' tasks: run them in the target's cluster, as the")
	w.comment("stack's roles, and nothing else.")
	w.open(`resource "aws_iam_role" "scheduler"`)
	w.attr("name", shorten(r.prefix+"-scheduler", 64))
	w.attr("assume_role_policy", r.trust("scheduler.amazonaws.com"))
	w.close()
	w.blank()
	var families []string
	for _, s := range r.t.Schedules {
		families = append(families, fmt.Sprintf(`"arn:${data.aws_partition.current.partition}:ecs:%s:%s:task-definition/%s:*"`, in.Target.Region, in.Target.Account, s.Task.Family))
	}
	roles := []string{"aws_iam_role.execution.arn"}
	if in.TaskRole != "" {
		roles = append(roles, quote(in.TaskRole))
	}
	w.open(`resource "aws_iam_role_policy" "scheduler"`)
	w.attr("name", "run-the-schedules")
	w.attr("role", expr("aws_iam_role.scheduler.id"))
	w.attr("policy", expr(fmt.Sprintf(`jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect    = "Allow"
        Action    = ["ecs:RunTask"]
        Resource  = [%s]
        Condition = { ArnEquals = { "ecs:cluster" = data.aws_ecs_cluster.stacks.arn } }
      },
      {
        Effect    = "Allow"
        Action    = ["iam:PassRole"]
        Resource  = [%s]
        Condition = { StringLike = { "iam:PassedToService" = "ecs-tasks.amazonaws.com" } }
      },
    ]
  })`, strings.Join(families, ", "), strings.Join(roles, ", "))))
	w.close()
	w.blank()
	for _, s := range r.t.Schedules {
		w.comment(fmt.Sprintf("%s: created when it first has a task definition to run.", s.Workload))
		w.open(fmt.Sprintf("resource \"aws_scheduler_schedule\" %q", s.Key))
		w.attr("count", expr(fmt.Sprintf("contains(keys(var.serving), %q) ? 1 : 0", s.Key)))
		w.attr("name", s.Name)
		w.attr("schedule_expression", s.Expression)
		w.attr("schedule_expression_timezone", s.TimeZone)
		if s.Suspended {
			// The CronJob is suspended: the schedule stays and starts nothing.
			w.attr("state", "DISABLED")
		}
		w.open("flexible_time_window")
		w.attr("mode", "OFF")
		w.close()
		w.open("target")
		w.attr("arn", expr("data.aws_ecs_cluster.stacks.arn"))
		w.attr("role_arn", expr("aws_iam_role.scheduler.arn"))
		w.open("ecs_parameters")
		w.attr("task_definition_arn", expr(fmt.Sprintf("var.serving[%q]", s.Key)))
		w.attr("launch_type", "FARGATE")
		w.attr("platform_version", "LATEST")
		w.attr("task_count", 1)
		w.open("network_configuration")
		w.attr("subnets", expr("local.subnets"))
		w.attr("security_groups", r.taskGroups())
		w.attr("assign_public_ip", false)
		w.close()
		w.close()
		w.open("retry_policy")
		w.attr("maximum_retry_attempts", 0)
		w.close()
		w.close()
		w.close()
		w.blank()
	}
}

func (r *renderer) renderOutputs(w *hcl) {
	defs := object{}
	for _, key := range r.order {
		defs[key] = expr("aws_ecs_task_definition." + key + ".arn")
	}
	w.comment("The task definitions this version registers, by key: what the services and")
	w.comment("schedules move to once the migration has run.")
	w.open(`output "task_definitions"`)
	w.attr("value", defs)
	w.close()
	w.blank()
	w.comment("What each service and schedule runs now.")
	w.open(`output "serving"`)
	w.attr("value", expr("var.serving"))
	w.close()
	w.blank()
	w.comment("Where a task the rollout runs once goes.")
	w.open(`output "run"`)
	w.attr("value", object{
		"cluster":         expr("data.aws_ecs_cluster.stacks.arn"),
		"subnets":         expr("local.subnets"),
		"security_groups": r.taskGroups(),
	})
	w.close()
	w.blank()
	w.comment("What holds data, and stays when the stack is removed.")
	w.open(`output "kept"`)
	w.attr("value", object{"volume": r.volume != nil, "registry": r.in.PullSecret != ""})
	w.close()
}
