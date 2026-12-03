package needs

import (
	"regexp"
	"strings"
	"testing"
)

// Every recipe's names carry the target, hold no doubled hyphen, and keep
// `open--work` apart from `open-work`.
func TestEveryRecipeNamesCarryTheTarget(t *testing.T) {
	bases := map[string]Request{"aws": request(), "gcp": gcpRequest(), "azure": azureRequest()}
	doubled := regexp.MustCompile(`"[a-z0-9-]*--[a-z0-9-]*"`)
	for _, r := range recipes {
		base := bases[r.cloud]
		with := func(change func(*Request)) Request {
			req := base
			req.Needs = map[string]Need{"thing": {Type: r.need}}
			change(&req)
			return req
		}
		name := func(req Request) string {
			res, err := (&Engine{}).Resolve(req)
			if err != nil {
				t.Fatalf("%s on %s: %v", r.need, r.cloud, err)
			}
			return res.Needs[0].Creates[0].Name
		}
		plain := with(func(*Request) {})
		other := with(func(req *Request) { req.Target.Name = "staging" })
		if a, b := name(plain), name(other); a == b || !strings.Contains(a, base.Target.Name) {
			t.Errorf("%s on %s: two targets are named %q and %q", r.need, r.cloud, a, b)
		}
		awkward := with(func(req *Request) { req.Stack = "open--work" })
		folded := with(func(req *Request) { req.Stack = "open-work" })
		if a, b := name(awkward), name(folded); a == b || strings.Contains(a, "--") {
			t.Errorf("%s on %s: open--work is named %q, open-work %q", r.need, r.cloud, a, b)
		}
		_, files, err := (&Engine{CacheDir: t.TempDir()}).Render(awkward)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(files[mainFile]), "\n") {
			// Labels and descriptions repeat the stack's name as it is written.
			if strings.Contains(line, "differently-stack") || strings.Contains(line, "description") || strings.HasPrefix(line, "#") {
				continue
			}
			if doubled.MatchString(line) {
				t.Errorf("%s on %s renders a doubled hyphen: %s", r.need, r.cloud, strings.TrimSpace(line))
			}
		}
		long := with(func(req *Request) {
			req.Installation, req.Stack = strings.Repeat("a", 40), strings.Repeat("b", 40)
		})
		if got := name(long); len(got) > 63 {
			t.Errorf("%s on %s: %q is %d characters", r.need, r.cloud, got, len(got))
		}
	}
	// A Key Vault's name is global: the same names in two subscriptions differ.
	a, b := azureRequest(), azureRequest()
	b.Target.Account = "11111111-1111-1111-1111-111111111111"
	_, one, _ := (&Engine{CacheDir: t.TempDir()}).Render(a)
	_, two, _ := (&Engine{CacheDir: t.TempDir()}).Render(b)
	vault := regexp.MustCompile(`"dfy-[0-9a-f]{20}"`)
	if x, y := vault.FindString(string(one[mainFile])), vault.FindString(string(two[mainFile])); x == "" || x == y {
		t.Errorf("the MySQL vault on Azure is %s in both subscriptions", x)
	}
}
