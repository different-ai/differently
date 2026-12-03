package prereq

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/different-ai/differently/internal/needs"
)

// fakeRunner is a machine with some programs at some versions.
type fakeRunner struct{ versions map[string]string }

func (f *fakeRunner) LookPath(name string) (string, error) {
	if _, ok := f.versions[name]; !ok {
		return "", errors.New("not found")
	}
	return "/fake/bin/" + name, nil
}

func (f *fakeRunner) Run(_ context.Context, c needs.Command) ([]byte, []byte, error) {
	v, ok := f.versions[c.Name]
	if !ok {
		return nil, nil, errors.New("not found")
	}
	if c.Name == "helm" {
		return []byte("v" + v), nil, nil
	}
	return []byte(fmt.Sprintf(`{"terraform_version":%q}`, v)), nil, nil
}

func mac(has ...string) *Machine {
	return &Machine{OS: "darwin", Has: func(p string) bool { return contains(has, p) }}
}

func TestCheck(t *testing.T) {
	run := &fakeRunner{versions: map[string]string{"tofu": "1.13.0", "terraform": "1.5.7", "helm": "3.7.2"}}
	ctx := context.Background()
	if s := Check(ctx, run, "tofu"); !s.OK || s.Version != "1.13.0" || s.Path != "/fake/bin/tofu" || s.Product != "OpenTofu" {
		t.Fatalf("tofu: %+v", s)
	}
	if s := Check(ctx, run, "terraform"); s.OK || !s.Found || !strings.Contains(s.Problem, "older than 1.11.1") {
		t.Fatalf("terraform: %+v", s)
	}
	if s := Check(ctx, run, "helm"); s.OK || !s.Found || !strings.Contains(s.Problem, "older than 3.8.0") {
		t.Fatalf("helm: %+v", s)
	}
	run.versions["helm"] = "4.3.1"
	if s := Check(ctx, run, "helm"); !s.OK || s.Version != "4.3.1" {
		t.Fatalf("helm 4: %+v", s)
	}
	if s := Check(ctx, &fakeRunner{}, "helm"); s.Found || s.OK {
		t.Fatalf("missing helm: %+v", s)
	}
}

func TestPick(t *testing.T) {
	ctx := context.Background()
	both := CheckAll(ctx, &fakeRunner{versions: map[string]string{"tofu": "1.13.0", "terraform": "1.17.3"}})
	if s, ok := Pick(both, Terraform, ""); !ok || s.Program != "tofu" {
		t.Fatalf("no choice takes tofu first: %+v", s)
	}
	if s, ok := Pick(both, Terraform, "terraform"); !ok || s.Program != "terraform" {
		t.Fatalf("the choice wins: %+v", s)
	}
	if s, ok := Pick(both, Helm, ""); ok || s.Program != "helm" || s.Found {
		t.Fatalf("helm is missing: %+v", s)
	}
	only := CheckAll(ctx, &fakeRunner{versions: map[string]string{"terraform": "1.17.3"}})
	if s, ok := Pick(only, Terraform, ""); !ok || s.Program != "terraform" {
		t.Fatalf("the installed one is taken: %+v", s)
	}
	if s, ok := Pick(only, Terraform, "tofu"); ok || s.Program != "tofu" {
		t.Fatalf("a choice that is not installed is not replaced: %+v", s)
	}
}

func TestMethodsPerMachine(t *testing.T) {
	has := func(programs ...string) func(string) bool {
		return func(p string) bool { return contains(programs, p) }
	}
	for _, c := range []struct {
		name    string
		machine Machine
		program string
		id      string
		first   string // the first line, "" when there is nothing to run
		sudo    bool
	}{
		{"mac tofu", Machine{OS: "darwin", Has: has("brew")}, "tofu", "brew", "brew install opentofu", false},
		{"mac terraform uses HashiCorp's tap", Machine{OS: "darwin", Has: has("brew")}, "terraform", "brew", "brew tap hashicorp/tap", false},
		{"mac helm", Machine{OS: "darwin", Has: has("brew")}, "helm", "brew", "brew install helm", false},
		{"mac without brew, helm", Machine{OS: "darwin", Has: has("curl")}, "helm", "script", "curl -fsSL -o get_helm.sh https://raw.githubusercontent.com/helm/helm/main/scripts/get-helm-4", true},
		{"mac without brew, terraform", Machine{OS: "darwin", Has: has("curl")}, "terraform", "docs", "", false},
		{"ubuntu tofu", Machine{OS: "linux", Distro: "ubuntu", Like: []string{"debian"}, Has: has("apt-get", "curl", "wget", "gpg", "sudo")}, "tofu", "deb", "curl --proto '=https' --tlsv1.2 -fsSL https://get.opentofu.org/install-opentofu.sh -o install-opentofu.sh", true},
		{"ubuntu terraform", Machine{OS: "linux", Distro: "ubuntu", Like: []string{"debian"}, Has: has("apt-get", "curl", "wget", "gpg", "sudo")}, "terraform", "apt", "wget -O - https://apt.releases.hashicorp.com/gpg | sudo gpg --dearmor -o /usr/share/keyrings/hashicorp-archive-keyring.gpg", true},
		{"ubuntu helm", Machine{OS: "linux", Distro: "ubuntu", Has: has("apt-get", "curl")}, "helm", "script", "curl -fsSL -o get_helm.sh https://raw.githubusercontent.com/helm/helm/main/scripts/get-helm-4", true},
		{"fedora tofu", Machine{OS: "linux", Distro: "fedora", Has: has("dnf", "curl", "wget", "sudo")}, "tofu", "rpm", "curl --proto '=https' --tlsv1.2 -fsSL https://get.opentofu.org/install-opentofu.sh -o install-opentofu.sh", true},
		{"fedora terraform", Machine{OS: "linux", Distro: "fedora", Has: has("dnf", "yum", "wget", "sudo")}, "terraform", "dnf-fedora", "wget -O- https://rpm.releases.hashicorp.com/fedora/hashicorp.repo | sudo tee /etc/yum.repos.d/hashicorp.repo", true},
		{"fedora helm", Machine{OS: "linux", Distro: "fedora", Has: has("dnf", "sudo", "curl")}, "helm", "dnf", "sudo dnf install helm", true},
		{"amazon linux terraform", Machine{OS: "linux", Distro: "amzn", Like: []string{"fedora"}, Has: has("yum", "sudo")}, "terraform", "yum-amazon", "sudo yum install -y yum-utils shadow-utils", true},
		{"rocky terraform", Machine{OS: "linux", Distro: "rocky", Like: []string{"rhel", "centos", "fedora"}, Has: has("yum", "dnf", "sudo")}, "terraform", "yum-rhel", "sudo yum install -y yum-utils", true},
		{"windows tofu", Machine{OS: "windows", Has: has("winget")}, "tofu", "winget", "winget install --exact --id=OpenTofu.Tofu", false},
		{"windows helm", Machine{OS: "windows", Has: has("winget")}, "helm", "winget", "winget install Helm.Helm", false},
		{"windows terraform has no command", Machine{OS: "windows", Has: has("winget")}, "terraform", "download", "", false},
		{"nothing known", Machine{OS: "linux", Distro: "alpine", Has: has()}, "tofu", "docs", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := Methods(c.program, c.machine)[0]
			first := ""
			if m.Runnable() {
				first = m.Lines[0]
			}
			if m.ID != c.id || first != c.first || m.Sudo != c.sudo || !strings.HasPrefix(m.Docs, "https://") {
				t.Fatalf("got %s %q sudo=%v docs=%s", m.ID, first, m.Sudo, m.Docs)
			}
			if _, ok := FindMethod(c.program, c.id, c.machine); !ok {
				t.Fatal("FindMethod does not find what Methods offers")
			}
		})
	}
	if _, ok := FindMethod("tofu", "winget", Machine{OS: "darwin", Has: has("brew")}); ok {
		t.Fatal("a method for another platform was offered")
	}
}

// Every line that fetches something names the publisher's own host, and
// nothing fetches a release archive: installing is the package manager's or
// the publisher's installer's work.
func TestMethodsFetchOnlyFromPublishers(t *testing.T) {
	hosts := []string{"https://get.opentofu.org/", "https://apt.releases.hashicorp.com", "https://rpm.releases.hashicorp.com/", "https://raw.githubusercontent.com/helm/helm/main/scripts/"}
	for _, m := range methods {
		for _, line := range m.Lines {
			for _, word := range strings.Fields(line) {
				if !strings.HasPrefix(word, "http") {
					continue
				}
				ok := false
				for _, h := range hosts {
					ok = ok || strings.HasPrefix(word, h)
				}
				if !ok || strings.HasSuffix(word, ".zip") || strings.HasSuffix(word, ".tar.gz") {
					t.Errorf("%s %s fetches %s", m.Program, m.ID, word)
				}
			}
		}
	}
}

func TestParseOSRelease(t *testing.T) {
	id, like := parseOSRelease(bufioScanner("NAME=\"Rocky Linux\"\nID=\"rocky\"\nID_LIKE=\"rhel centos fedora\"\n"))
	if id != "rocky" || strings.Join(like, ",") != "rhel,centos,fedora" {
		t.Fatalf("%s %v", id, like)
	}
}

// recorder is an Installer that installs by changing the fake machine.
type recorder struct {
	run   *fakeRunner
	gives map[string]string // program → version the install leaves
	ran   []Method
}

func (r *recorder) install(_ context.Context, m Method, _ io.Reader, _ io.Writer) error {
	r.ran = append(r.ran, m)
	if v, ok := r.gives[m.Program]; ok {
		r.run.versions[m.Program] = v
	}
	return nil
}

func TestRequireInstalledAsksNothing(t *testing.T) {
	run := &fakeRunner{versions: map[string]string{"terraform": "1.17.3", "helm": "3.15.0"}}
	rec := &recorder{run: run}
	var out bytes.Buffer
	s, err := Require(context.Background(), Options{Kind: Terraform, Run: run, Machine: mac("brew"), Installer: rec.install, Out: &out, Interactive: true, In: strings.NewReader("")})
	if err != nil || s.Program != "terraform" || out.Len() != 0 || len(rec.ran) != 0 {
		t.Fatalf("%+v %v %q", s, err, out.String())
	}
	if s, err := Require(context.Background(), Options{Kind: Helm, Run: run, Machine: mac("brew")}); err != nil || s.Program != "helm" {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestRequireWithoutATerminalRefusesWithTheCommand(t *testing.T) {
	run := &fakeRunner{versions: map[string]string{}}
	rec := &recorder{run: run}
	_, err := Require(context.Background(), Options{Kind: Terraform, Purpose: "a stack with a managed need", Run: run, Machine: mac("brew"), Installer: rec.install})
	var r *Refusal
	if !errors.As(err, &r) || !IsRefusal(err) {
		t.Fatalf("want a refusal, got %v", err)
	}
	for _, want := range []string{"Neither `tofu` nor `terraform` is installed", "a stack with a managed need", "1.11.1", "brew install opentofu", "brew tap hashicorp/tap", "brew install hashicorp/tap/terraform", "--install-tools"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q:\n%s", want, err)
		}
	}
	if len(rec.ran) != 0 {
		t.Fatal("something was installed with no terminal and no flag")
	}

	_, err = Require(context.Background(), Options{Kind: Helm, Purpose: "deploying an application", Run: run, Machine: mac("brew"), Installer: rec.install})
	if err == nil || !strings.Contains(err.Error(), "`helm` is not installed") || !strings.Contains(err.Error(), "brew install helm") || len(rec.ran) != 0 {
		t.Fatalf("helm: %v", err)
	}
}

func TestRequireInstallFlag(t *testing.T) {
	run := &fakeRunner{versions: map[string]string{}}
	rec := &recorder{run: run, gives: map[string]string{"tofu": "1.13.0", "helm": "4.3.1"}}
	// Two tools could be installed and nobody is there to pick.
	_, err := Require(context.Background(), Options{Kind: Terraform, Install: true, Run: run, Machine: mac("brew"), Installer: rec.install})
	if err == nil || !strings.Contains(err.Error(), "DIFFERENTLY_TERRAFORM=tofu") || len(rec.ran) != 0 {
		t.Fatalf("want to be told to pick, got %v", err)
	}
	var out bytes.Buffer
	chosen := ""
	s, err := Require(context.Background(), Options{Kind: Terraform, Prefer: "tofu", Install: true, Run: run, Machine: mac("brew"), Installer: rec.install, Out: &out,
		Chosen: func(p string) error { chosen = p; return nil }})
	if err != nil || s.Program != "tofu" || s.Version != "1.13.0" || chosen != "tofu" {
		t.Fatalf("%+v %v chosen=%q", s, err, chosen)
	}
	if len(rec.ran) != 1 || rec.ran[0].Command() != "brew install opentofu" || !strings.Contains(out.String(), "brew install opentofu") {
		t.Fatalf("ran %+v\n%s", rec.ran, out.String())
	}
	if s, err := Require(context.Background(), Options{Kind: Helm, Install: true, Run: run, Machine: mac("brew"), Installer: rec.install}); err != nil || s.Version != "4.3.1" {
		t.Fatalf("helm: %+v %v", s, err)
	}
}

func TestRequireAtATerminal(t *testing.T) {
	ctx := context.Background()
	t.Run("pick terraform and say yes", func(t *testing.T) {
		run := &fakeRunner{versions: map[string]string{}}
		rec := &recorder{run: run, gives: map[string]string{"terraform": "1.17.3"}}
		var out bytes.Buffer
		chosen := ""
		s, err := Require(ctx, Options{Kind: Terraform, Interactive: true, In: strings.NewReader("2\ny\n"), Out: &out, Run: run, Machine: mac("brew"), Installer: rec.install,
			Chosen: func(p string) error { chosen = p; return nil }})
		if err != nil || s.Program != "terraform" || chosen != "terraform" {
			t.Fatalf("%+v %v\n%s", s, err, out.String())
		}
		shown := out.String()
		if i, j := strings.Index(shown, "brew install hashicorp/tap/terraform"), strings.Index(shown, "Run it now?"); i < 0 || j < i {
			t.Fatalf("the command is not shown before the question:\n%s", shown)
		}
	})
	t.Run("no installs nothing", func(t *testing.T) {
		run := &fakeRunner{versions: map[string]string{}}
		rec := &recorder{run: run}
		for _, answers := range []string{"n\n", "1\nn\n", "1\n\n", ""} {
			_, err := Require(ctx, Options{Kind: Terraform, Interactive: true, In: strings.NewReader(answers), Out: io.Discard, Run: run, Machine: mac("brew"), Installer: rec.install})
			if !IsRefusal(err) || len(rec.ran) != 0 {
				t.Fatalf("answers %q: %v, ran %d", answers, err, len(rec.ran))
			}
		}
	})
	t.Run("too old offers the same tool", func(t *testing.T) {
		run := &fakeRunner{versions: map[string]string{"terraform": "1.5.7"}}
		rec := &recorder{run: run, gives: map[string]string{"terraform": "1.17.3"}}
		var out bytes.Buffer
		s, err := Require(ctx, Options{Kind: Terraform, Purpose: "a cluster", Interactive: true, In: strings.NewReader("y\n"), Out: &out, Run: run, Machine: mac("brew"), Installer: rec.install})
		if err != nil || s.Version != "1.17.3" || !strings.Contains(out.String(), "Terraform 1.5.7 is installed, and a cluster needs 1.11.1 or later.") {
			t.Fatalf("%+v %v\n%s", s, err, out.String())
		}
	})
	t.Run("an install that changes nothing is a refusal", func(t *testing.T) {
		run := &fakeRunner{versions: map[string]string{"terraform": "1.5.7"}}
		rec := &recorder{run: run}
		_, err := Require(ctx, Options{Kind: Terraform, Interactive: true, In: strings.NewReader("y\n"), Out: io.Discard, Run: run, Machine: mac("brew"), Installer: rec.install})
		if !IsRefusal(err) || !strings.Contains(err.Error(), "still 1.5.7") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("the other tool is offered when it is already good", func(t *testing.T) {
		run := &fakeRunner{versions: map[string]string{"tofu": "1.9.0", "terraform": "1.17.3"}}
		_, err := Require(ctx, Options{Kind: Terraform, Run: run, Machine: mac("brew")})
		if err == nil || !strings.Contains(err.Error(), "differently tools use terraform") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("nothing to run is a refusal with the page", func(t *testing.T) {
		run := &fakeRunner{versions: map[string]string{}}
		rec := &recorder{run: run}
		_, err := Require(ctx, Options{Kind: Terraform, Prefer: "terraform", Interactive: true, In: strings.NewReader("y\n"), Out: io.Discard, Run: run,
			Machine: &Machine{OS: "windows", Has: func(string) bool { return true }}, Installer: rec.install})
		if !IsRefusal(err) || !strings.Contains(err.Error(), "https://developer.hashicorp.com/terraform/install") || len(rec.ran) != 0 {
			t.Fatalf("%v", err)
		}
	})
	t.Run("a bad choice is refused", func(t *testing.T) {
		if _, err := Require(ctx, Options{Kind: Terraform, Prefer: "pulumi", Run: &fakeRunner{}}); !IsRefusal(err) {
			t.Fatalf("%v", err)
		}
	})
}

// A real run: programs on a PATH of our own, with a fake `brew` that
// installs a fake `tofu`. Nothing outside the test's directory is touched.
func TestRequireRunsThePackageManager(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake package manager is a shell script")
	}
	bin := t.TempDir()
	for _, name := range []string{"sh", "cat", "chmod"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Skip(name + " is not installed")
		}
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(bin, "brew.log")
	brew := `#!/bin/sh
echo "brew $*" >> "` + log + `"
[ "$1 $2" = "install opentofu" ] || exit 1
cat > "` + bin + `/tofu" <<'EOF'
#!/bin/sh
echo '{"terraform_version":"1.13.0"}'
EOF
chmod +x "` + bin + `/tofu"
echo "installed opentofu"
`
	if err := os.WriteFile(filepath.Join(bin, "brew"), []byte(brew), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	machine := ThisMachine(exec.LookPath)
	machine.OS = "darwin"

	var out bytes.Buffer
	_, err := Require(context.Background(), Options{Kind: Terraform, Prefer: "tofu", Machine: &machine, Out: &out})
	if !IsRefusal(err) {
		t.Fatalf("want a refusal before any install, got %v", err)
	}
	if _, statErr := os.Stat(log); statErr == nil {
		t.Fatal("the package manager ran without a yes")
	}

	s, err := Require(context.Background(), Options{Kind: Terraform, Prefer: "tofu", Machine: &machine, Interactive: true, In: strings.NewReader("y\n"), Out: &out})
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if s.Program != "tofu" || s.Version != "1.13.0" || s.Path != filepath.Join(bin, "tofu") {
		t.Fatalf("%+v", s)
	}
	ran, _ := os.ReadFile(log)
	if string(ran) != "brew install opentofu\n" {
		t.Fatalf("brew ran %q", ran)
	}
	if !strings.Contains(out.String(), "installed opentofu") || !strings.Contains(out.String(), "OpenTofu 1.13.0 is installed") {
		t.Fatalf("output:\n%s", out.String())
	}
}

func bufioScanner(s string) *bufio.Scanner { return bufio.NewScanner(strings.NewReader(s)) }
