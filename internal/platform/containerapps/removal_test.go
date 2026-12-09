package containerapps

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var resourceRE = regexp.MustCompile(`(?m)^resource "(\w+)" "([\w-]+)"`)

// What remove applies: nothing of the stack's, with its vault, its file
// share and the share's backups left out of the state and in the resource
// group.
func TestRemovedGolden(t *testing.T) {
	golden(t, "removed", RemovalMain("check", specOf(t, "hello").Target))
}

// A removal keeps the data: every resource a stack's recipe writes is
// either one that holds data or backs it up, which the removed
// configuration leaves (a removed block that does not destroy), or one a
// new apply makes again. A new resource in the recipe has to be put on one
// side here.
func TestARemovalLeavesWhatHoldsData(t *testing.T) {
	madeAgain := regexp.MustCompile(`^(azurerm_role_assignment\.vault_reader|time_sleep\.vault|azapi_resource\.(app|job|certificate|routes)[\w-]*)$`)
	removed := string(RemovalMain("check", specOf(t, "hello").Target))
	if resourceRE.MatchString(removed) {
		t.Errorf("the removed configuration still makes something:\n%s", removed)
	}
	seen := map[string]bool{}
	for _, name := range []string{"hello", "notes", "platforms", "secret-files", "openwork-routes"} {
		main, err := os.ReadFile(filepath.Join("testdata", name, "main.tf"))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range resourceRE.FindAllStringSubmatch(string(main), -1) {
			address := m[1] + "." + m[2]
			switch {
			case HoldsData(address):
				seen[address] = true
				if !regexp.MustCompile(`removed \{\n\s+from = ` + regexp.QuoteMeta(address) + `\n\s+lifecycle \{\n\s+destroy = false`).MatchString(removed) {
					t.Errorf("%s: a removal does not leave %s:\n%s", name, address, removed)
				}
			case !madeAgain.MatchString(address):
				t.Errorf("%s: %s is neither data a removal leaves nor one of what a new apply makes again", name, address)
			}
		}
	}
	for _, d := range dataResources {
		if !seen[d.address] {
			t.Errorf("no fixture has %s, so this test did not see it left", d.address)
		}
		if strings.Count(removed, "from = "+d.address+"\n") != 1 {
			t.Errorf("the removed configuration names %s %d times", d.address, strings.Count(removed, "from = "+d.address+"\n"))
		}
	}
}
