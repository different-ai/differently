package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Practice mode simulates a stack's managed needs too: the database and cache
// a cloud runs for a stack. The needs engine renders them as Terraform in the
// stack's folder, and the simulated Terraform tool plans the resources that
// file declares, applies them in a few steps, and gives outputs in the shape
// each recipe reads. The simulated CLIs answer the state, password and
// snapshot commands. Nothing is created, and every password is a practice one.

// practiceNeeds is what the simulation holds for one stack's needs folder.
type practiceNeeds struct {
	Stack   string                    `json:"stack"`
	Planned []practiceNeedResource    `json:"planned"`
	Applied bool                      `json:"applied"`
	Outputs map[string]map[string]any `json:"outputs"`
}

type practiceNeedResource struct {
	Address string `json:"address"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Role    string `json:"role"`
}

// practiceNeedsDir matches the folder the needs engine renders a stack's
// needs in: rendered/<target>/stacks/<stack>.
var practiceNeedsDir = regexp.MustCompile(`[\\/]rendered[\\/][^\\/]+[\\/]stacks[\\/]([^\\/]+)$`)

var (
	practiceResource = regexp.MustCompile(`(?m)^resource "([a-zA-Z0-9_]+)" "([a-zA-Z0-9_]+)"`)
	practiceModule   = regexp.MustCompile(`(?m)^module "([a-zA-Z0-9_]+)" \{\s*\n\s*source\s*=\s*"([^"]+)"`)
	practiceOutput   = regexp.MustCompile(`(?ms)^output "([a-zA-Z0-9_]+)" \{\s*\n\s*value = \{\n(.*?)\n  \}`)
	practiceField    = regexp.MustCompile(`(?m)^\s+([a-z_]+)\s*=\s*(.+?)\s*$`)
	practiceProjectF = regexp.MustCompile(`(?m)^\s*project(?:_id)?\s*=\s*"([^"]+)"`)
	practiceRegionF  = regexp.MustCompile(`(?m)^\s*(?:region|location)\s*=\s*"([^"]+)"`)
)

// practiceModulePrimary is the resource each recipe's module creates as the
// need itself, which the plan marks as the database or cache.
var practiceModulePrimary = []struct{ source, resource string }{
	{"sql-db/google", "google_sql_database_instance.default"},
	{"avm-res-dbformysql-flexibleserver", "azurerm_mysql_flexible_server.this"},
	{"avm-res-dbforpostgresql-flexibleserver", "azurerm_postgresql_flexible_server.this"},
	{"terraform-aws-modules/rds", "module.db_instance.aws_db_instance.this[0]"},
	{"terraform-aws-modules/elasticache", "aws_elasticache_replication_group.this[0]"},
	{"terraform-aws-modules/s3-bucket", "aws_s3_bucket.this[0]"},
}

// needsStack says which stack's needs a folder holds, "" for any other folder.
func needsStack(dir string) string {
	if m := practiceNeedsDir.FindStringSubmatch(filepath.Clean(dir)); m != nil {
		return m[1]
	}
	return ""
}

// readNeedsFile reads what the rendered file declares: its resources, the
// primary resource of each module, and each need's outputs with practice
// values in place of what the cloud would give.
func readNeedsFile(dir, stack string) ([]practiceNeedResource, map[string]map[string]any, error) {
	file, ok := practiceFile(filepath.Join(dir, "main.tf"))
	if !ok {
		return nil, nil, toolFails("Error: practice mode reads files only inside its own folder")
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, nil, toolFails("Error: %v", err)
	}
	text := string(b)
	var planned []practiceNeedResource
	for _, m := range practiceResource.FindAllStringSubmatch(text, -1) {
		planned = append(planned, practiceNeedResource{Address: m[1] + "." + m[2], Type: m[1], Name: m[2], Role: m[2]})
	}
	for _, m := range practiceModule.FindAllStringSubmatch(text, -1) {
		resource := "terraform_data.practice"
		for _, p := range practiceModulePrimary {
			if strings.Contains(m[2], p.source) {
				resource = p.resource
			}
		}
		parts := strings.Split(strings.TrimPrefix(resource, "module.db_instance."), ".")
		planned = append(planned, practiceNeedResource{Address: "module." + m[1] + "." + resource, Type: parts[0], Name: "this", Role: m[1]})
	}
	project, region := practiceProject, "practice-region"
	if m := practiceProjectF.FindStringSubmatch(text); m != nil {
		project = m[1]
	}
	if m := practiceRegionF.FindStringSubmatch(text); m != nil {
		region = m[1]
	}
	outputs := map[string]map[string]any{}
	for _, m := range practiceOutput.FindAllStringSubmatch(text, -1) {
		role, values := m[1], map[string]any{}
		for _, f := range practiceField.FindAllStringSubmatch(m[2], -1) {
			values[f[1]] = practiceOutputValue(f[1], f[2], stack, role, project, region)
		}
		outputs[role] = values
	}
	return planned, outputs, nil
}

// practiceOutputValue is a literal as the file has it, and in place of a
// reference to what the cloud creates, a practice value of the same shape.
func practiceOutputValue(key, expr, stack, role, project, region string) any {
	if s, err := strconv.Unquote(expr); err == nil {
		return s
	}
	if n, err := strconv.Atoi(expr); err == nil {
		return n
	}
	name := stack + "-" + role
	switch key {
	case "host":
		return name + ".practice.internal"
	case "password_secret":
		return "projects/" + project + "/secrets/" + name + "-password"
	case "instance":
		return "projects/" + project + "/locations/" + region + "/instances/" + name
	case "vault":
		return "kv-practice-" + role
	case "secret":
		return role + "-password"
	case "name":
		return name
	case "password_secret_arn":
		// RDS keeps a database's password as JSON in a secret it names rds!…
		if role == "database" {
			return "arn:aws:secretsmanager:" + region + ":" + practiceAWSAccount + ":secret:rds!" + name
		}
		return "arn:aws:secretsmanager:" + region + ":" + practiceAWSAccount + ":secret:" + name
	}
	return "practice-" + key
}

// tofuNeeds is the simulated Terraform tool in a stack's needs folder.
func (p *practice) tofuNeeds(ctx context.Context, dir, stack string, words, args []string) (string, error) {
	n := p.st.Needs[dir]
	switch words[0] {
	case "init":
		practiceSay(ctx, "Initializing the backend (practice: nothing is downloaded)")
		return "", nil
	case "plan":
		planned, outputs, err := readNeedsFile(dir, stack)
		if err != nil {
			return "", err
		}
		if n == nil {
			n = &practiceNeeds{Stack: stack}
			p.st.Needs[dir] = n
		}
		n.Planned = planned
		if !n.Applied {
			n.Outputs = outputs
		}
		if file := flagValue(args, "-out"); file != "" {
			if !filepath.IsAbs(file) {
				file = filepath.Join(dir, file)
			}
			file, ok := practiceFile(file)
			if !ok {
				return "", toolFails("Error: practice mode writes a plan only inside its own folder")
			}
			if err := os.WriteFile(file, []byte(practiceJSON(planned)), 0o600); err != nil {
				return "", toolFails("Error: %v", err)
			}
		}
		practiceSay(ctx, "Plan: practice mode reads no real cloud")
		return "", nil
	case "show":
		if n == nil || n.Applied {
			return `{"resource_changes":[]}`, nil
		}
		type change struct {
			Actions []string       `json:"actions"`
			After   map[string]any `json:"after"`
		}
		type resource struct {
			Address string `json:"address"`
			Mode    string `json:"mode"`
			Type    string `json:"type"`
			Name    string `json:"name"`
			Change  change `json:"change"`
		}
		out := []resource{}
		for _, r := range n.Planned {
			out = append(out, resource{Address: r.Address, Mode: "managed", Type: r.Type, Name: r.Name,
				Change: change{Actions: []string{"create"}, After: map[string]any{"name": stack + "-" + r.Role}}})
		}
		return practiceJSON(map[string]any{"resource_changes": out}), nil
	case "output":
		if n == nil || !n.Applied {
			return "{}", nil
		}
		value := func(v any) map[string]any { return map[string]any{"value": v} }
		out := map[string]any{"differently_tool": value("tofu")}
		for role, values := range n.Outputs {
			out[role] = value(values)
		}
		return practiceJSON(out), nil
	case "apply":
		if n == nil || len(n.Planned) == 0 {
			return "", toolFails("Error: no plan was made in %s", dir)
		}
		roles := map[string]bool{}
		for role := range n.Outputs {
			roles[role] = true
		}
		var steps []string
		for role := range roles {
			steps = append(steps, "Creating the "+role, "Still creating the "+role+" (a managed "+role+" takes several minutes in a real cloud)")
		}
		steps = append(steps, fmt.Sprintf("Apply complete! Resources: %d added (practice: nothing was created)", len(n.Planned)))
		for _, step := range steps {
			practiceSay(ctx, "%s", step)
			p.mu.Unlock()
			err := p.wait(ctx, 900*time.Millisecond)
			p.mu.Lock()
			if err != nil {
				return "", toolFails("Error: the apply was interrupted")
			}
		}
		n.Applied = true
		return "", nil
	}
	p.mu.Unlock()
	err := p.unanswered("tofu", args)
	p.mu.Lock()
	return "", err
}

// needsStateLocked says whether a stack's needs state exists: an apply made it.
func (p *practice) needsStateLocked(key string) bool {
	for _, n := range p.st.Needs {
		if n.Applied && strings.Contains(key, "stacks/"+n.Stack+"/") {
			return true
		}
	}
	return false
}

// practiceSecretValue is the practice value a secret holds: never a real one.
func practiceSecretValue(name string) string {
	switch {
	case strings.Contains(name, "rds!"):
		return `{"username":"differently","password":"practice-database-password"}`
	case strings.Contains(name, "cache"):
		return "practice-cache-password"
	}
	return "practice-database-password"
}
