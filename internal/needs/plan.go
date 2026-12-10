package needs

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
)

// planJSON is the part of `tofu show -json PLAN` (the same in Terraform)
// that says what would change.
type planJSON struct {
	ResourceChanges []struct {
		Address string `json:"address"`
		Mode    string `json:"mode"`
		Type    string `json:"type"`
		Name    string `json:"name"`
		Change  struct {
			Actions []string       `json:"actions"`
			Before  map[string]any `json:"before"`
			After   map[string]any `json:"after"`
		} `json:"change"`
	} `json:"resource_changes"`
}

// parsePlan turns the tool's plan into changes a person can read, each tied
// to the need it belongs to.
func parsePlan(raw []byte, req Request, res Resolution) (Plan, error) {
	var p planJSON
	if err := json.Unmarshal(raw, &p); err != nil {
		return Plan{}, fmt.Errorf("the plan is not JSON: %w", err)
	}
	managed := map[string]ResolvedNeed{}
	for _, n := range res.Needs {
		if n.Provider == ProviderManaged {
			managed[n.Role] = n
		}
	}
	var plan Plan
	touched := map[string]bool{}
	for _, rc := range p.ResourceChanges {
		if rc.Mode != "managed" {
			continue
		}
		action := planAction(rc.Change.Actions)
		if action == "" {
			continue
		}
		c := Change{Action: action, Type: rc.Type, Address: rc.Address, Role: roleOf(rc.Address, rc.Name, managed)}
		// A new service account has its account_id; its name is known after.
		for _, key := range []string{"identifier", "replication_group_id", "bucket", "account_id", "name", "id"} {
			if s, ok := rc.Change.After[key].(string); ok && s != "" {
				c.Name = s
				break
			}
			if s, ok := rc.Change.Before[key].(string); ok && s != "" {
				c.Name = s
				break
			}
		}
		if n, ok := managed[c.Role]; ok {
			touched[c.Role] = true
			r := findRecipe(n.Type, req.Target.Cloud)
			if rc.Type == r.primaryType {
				c.Primary = true
				switch action {
				case ActionReplace:
					c.Effect = EffectReplace
					plan.Irreversible = append(plan.Irreversible, fmt.Sprintf("The %s of stack %s would be replaced by a new, empty one. Differently does not move data.", c.Role, req.Stack))
				case ActionDestroy:
					plan.Irreversible = append(plan.Irreversible, fmt.Sprintf("The %s of stack %s would be deleted.", c.Role, req.Stack))
				case ActionChange:
					c.Effect = EffectOnline
					for _, attr := range changedAttributes(rc.Change.Before, rc.Change.After) {
						c.Changed = append(c.Changed, attr)
						if r.effects[attr] == EffectRestart {
							c.Effect = EffectRestart
						}
					}
				}
			}
			if liftsProtection(c, n) {
				plan.Irreversible = append(plan.Irreversible, fmt.Sprintf("This lifts the protection against deletion of the %s of stack %s (deletionProtection is off): Differently still never deletes it, but the cloud no longer refuses to.", c.Role, req.Stack))
			}
		}
		if action == ActionDestroy && rc.Type == "google_sql_database_instance" {
			c.FinalBackupDays = finalBackupDays(rc.Change.Before)
		}
		if action == ActionDestroy && rc.Type == "aws_db_instance" && rc.Change.Before["skip_final_snapshot"] == false {
			c.FinalSnapshot, _ = rc.Change.Before["final_snapshot_identifier"].(string)
		}
		if action == ActionDestroy {
			if why := protectedBy(rc.Type, rc.Change.Before); why != "" {
				what := c.Type
				if c.Name != "" {
					what += " " + c.Name
				}
				if role := formerRole(rc.Address, rc.Name); c.Role != "" || role != "" {
					if c.Role != "" {
						role = c.Role
					}
					what = "needs." + role + " (" + what + ")"
				}
				plan.Protected = append(plan.Protected, what+": "+why)
			}
		}
		// A removed need can still hold data in the state, even when the
		// file reuses its role for a different kind of managed resource.
		if !c.Primary && (action == ActionDestroy || action == ActionReplace) && holdsData(rc.Type, req.Target.Cloud) {
			c.Primary, c.Role, c.Removed = true, formerRole(rc.Address, rc.Name), true
			plan.Irreversible = append(plan.Irreversible, fmt.Sprintf("The %s of stack %s is no longer a managed need in the file, and it would be deleted.", c.Role, req.Stack))
		}
		plan.Changes = append(plan.Changes, c)
	}
	// A need that is being created brings its recipe's own list.
	for _, role := range sortedRoles(touched) {
		for _, c := range plan.Changes {
			if c.Role == role && c.Primary && c.Action == ActionCreate {
				plan.Irreversible = append(plan.Irreversible, managed[role].Irreversible...)
			}
		}
	}
	sort.SliceStable(plan.Changes, func(i, j int) bool {
		a, b := plan.Changes[i], plan.Changes[j]
		if a.Role != b.Role {
			return a.Role < b.Role
		}
		if a.Primary != b.Primary {
			return a.Primary
		}
		return a.Address < b.Address
	})
	return plan, nil
}

// protectionAttributes are the attributes of a need's own resource that
// hold its protection against deletion.
var protectionAttributes = []string{"deletion_protection", "deletion_protection_enabled", "force_destroy"}

// liftsProtection reports whether a change takes a need's protection
// against deletion away: the need's own flag turned off, or its lock
// deleted, while the file has deletionProtection off.
func liftsProtection(c Change, n ResolvedNeed) bool {
	if on, offered := n.Values["deletionProtection"].(bool); !offered || on {
		return false
	}
	if c.Type == "azurerm_management_lock" {
		return c.Action == ActionDestroy || c.Action == ActionReplace
	}
	for _, attr := range c.Changed {
		if slices.Contains(protectionAttributes, attr) {
			return true
		}
	}
	return false
}

// finalBackupDays reads a Cloud SQL instance's final backup from its state:
// the days the backup it takes when deleted is kept, 0 for none.
func finalBackupDays(before map[string]any) int {
	first := func(v any) map[string]any {
		switch v := v.(type) {
		case []any:
			if len(v) > 0 {
				m, _ := v[0].(map[string]any)
				return m
			}
		case map[string]any:
			return v
		}
		return nil
	}
	config := first(first(before["settings"])["final_backup_config"])
	if config["enabled"] != true {
		return 0
	}
	days, _ := config["retention_days"].(float64)
	return max(int(days), 1)
}

// protectedBy says why the cloud refuses to delete a resource as the state
// holds it, "" when nothing does: its deletion protection on, a bucket
// that may not be emptied, or a CanNotDelete lock.
func protectedBy(resourceType string, before map[string]any) string {
	switch {
	case before["deletion_protection"] == true:
		return "deletion protection is on"
	case before["deletion_protection_enabled"] == true:
		return "deletion protection is on in the cloud's own API"
	case (resourceType == "aws_s3_bucket" || resourceType == "google_storage_bucket") && before["force_destroy"] == false:
		return "deletion protection is on: the bucket keeps its objects, so the cloud refuses to delete it while it holds any"
	case resourceType == "azurerm_management_lock":
		return "deletion protection is on: a CanNotDelete lock"
	}
	return ""
}

// holdsData reports whether a resource type is some recipe's own need on
// the cloud: a database or a cache, as against what surrounds one.
func holdsData(resourceType, cloud string) bool {
	for _, r := range recipes {
		if r.cloud == cloud && r.primaryType == resourceType {
			return true
		}
	}
	return false
}

// formerRole is the need a resource belonged to, read from its address the
// way a recipe names things: module.<role>.… or a resource named <role>.
func formerRole(address, name string) string {
	if rest, ok := strings.CutPrefix(address, "module."); ok {
		role, _, _ := strings.Cut(rest, ".")
		return role
	}
	return name
}

func planAction(actions []string) string {
	switch strings.Join(actions, ",") {
	case "create":
		return ActionCreate
	case "update":
		return ActionChange
	case "delete,create", "create,delete":
		return ActionReplace
	case "delete":
		return ActionDestroy
	}
	return "" // no-op, read
}

// roleOf finds the need a resource belongs to: a recipe names its module
// and its own resources after the role.
func roleOf(address, name string, managed map[string]ResolvedNeed) string {
	// The module first: a resource inside module.database is the
	// database's, whatever the resource itself is called. Modules call
	// theirs "this" and "default", which a need may be called too.
	if rest, ok := strings.CutPrefix(address, "module."); ok {
		role, _, _ := strings.Cut(rest, ".")
		if _, ok := managed[role]; ok {
			return role
		}
		return ""
	}
	if _, ok := managed[name]; ok {
		return name
	}
	return ""
}

// changedAttributes lists the top-level attributes whose values differ.
func changedAttributes(before, after map[string]any) []string {
	var out []string
	for key, a := range after {
		if b, ok := before[key]; ok && !reflect.DeepEqual(a, b) {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

func sortedRoles(m map[string]bool) []string {
	roles := make([]string, 0, len(m))
	for role := range m {
		roles = append(roles, role)
	}
	sort.Strings(roles)
	return roles
}

// Text is the change in the words `differently diff` uses.
func (c Change) Text() string {
	symbol := map[string]string{ActionCreate: "+", ActionChange: "~", ActionReplace: "-/+", ActionDestroy: "-"}[c.Action]
	line := fmt.Sprintf("%s %s", symbol, c.Type)
	if c.Name != "" {
		line += " " + c.Name
	}
	switch {
	case c.Removed:
		line += "   no longer a need in the file"
	case c.Action == ActionReplace && c.Primary:
		line += "   replaced by a new, empty one"
	case c.Effect == EffectRestart:
		line += "   restarts (" + strings.Join(c.Changed, ", ") + ")"
	case c.Effect == EffectOnline && len(c.Changed) > 0:
		line += "   online (" + strings.Join(c.Changed, ", ") + ")"
	}
	return line
}
