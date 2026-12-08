package ecs

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var resourceRE = regexp.MustCompile(`(?m)^resource "(\w+)" "(\w+)"`)

// A removal keeps the data, as on every platform: the secrets, the volume
// with its backups and the logs are still in the configuration that stays
// of a removed stack, under the same addresses, so applying it destroys
// none of them. What ran the stack is not.
func TestARemovalLeavesWhatHoldsData(t *testing.T) {
	data := map[string]bool{
		"aws_secretsmanager_secret": true, "aws_cloudwatch_log_group": true,
		"aws_efs_file_system": true, "aws_backup_vault": true, "aws_backup_plan": true, "aws_backup_selection": true,
	}
	seen := map[string]bool{}
	for _, name := range []string{"hello", "notes", "platforms"} {
		main, err := os.ReadFile(filepath.Join("testdata", name, "main.tf"))
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join("testdata", name+"-removed", "main.tf"))
		if err != nil {
			t.Fatal(err)
		}
		removed := string(b)
		for _, m := range resourceRE.FindAllStringSubmatch(string(main), -1) {
			if data[m[1]] {
				seen[m[1]] = true
				if !strings.Contains(removed, m[0]+" {") {
					t.Errorf("%s: a removal destroys %s.%s, which holds the stack's data", name, m[1], m[2])
				}
			}
		}
		for _, gone := range []string{"aws_ecs_service", "aws_ecs_task_definition", "aws_lb", "aws_scheduler_schedule", "aws_efs_mount_target"} {
			if strings.Contains(removed, `resource "`+gone+`"`) {
				t.Errorf("%s: a removed stack still has a %s", name, gone)
			}
		}
	}
	for kind := range data {
		if !seen[kind] {
			t.Errorf("no fixture has a %s, so this test did not see it left", kind)
		}
	}
}
