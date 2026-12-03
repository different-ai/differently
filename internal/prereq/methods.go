package prereq

import (
	"bufio"
	"os"
	"runtime"
	"strings"
)

// Method is one official way to install a program on one kind of machine.
// Every line is a constant from this file, taken from the publisher's own
// install page (Docs); nothing in a Method comes from a request or a file.
type Method struct {
	ID      string `json:"id"`
	Program string `json:"program"`
	// Label names the method: "Homebrew", "apt (HashiCorp's repository)".
	Label string `json:"label"`
	// Lines are the shell commands, shown exactly and run in order with
	// `sh -e` (on Windows each line is one program and its arguments).
	// Empty when the publisher gives nothing to run here: the person follows
	// Docs.
	Lines []string `json:"lines,omitempty"`
	// Sudo marks a method that asks for the person's password, which needs
	// a terminal. The local console shows it and does not run it.
	Sudo bool `json:"sudo,omitempty"`
	// Docs is the publisher's page the lines come from.
	Docs string `json:"docs"`
	// Note is one thing worth knowing before saying yes.
	Note string `json:"note,omitempty"`

	needs []string // programs the lines call
	when  func(Machine) bool
}

// Command is the method as one text, a line per command.
func (m Method) Command() string { return strings.Join(m.Lines, "\n") }

// Runnable reports whether there is anything to run.
func (m Method) Runnable() bool { return len(m.Lines) > 0 }

// Machine is what choosing a method depends on.
type Machine struct {
	OS string // runtime.GOOS
	// Distro and Like are ID and ID_LIKE from /etc/os-release on Linux.
	Distro string
	Like   []string
	// Has reports whether a program is on the PATH.
	Has func(program string) bool
}

func (m Machine) has(programs ...string) bool {
	for _, p := range programs {
		if m.Has == nil || !m.Has(p) {
			return false
		}
	}
	return true
}

func (m Machine) is(distros ...string) bool {
	for _, d := range distros {
		if m.Distro == d || contains(m.Like, d) {
			return true
		}
	}
	return false
}

// ThisMachine describes the machine `differently` runs on.
func ThisMachine(lookPath func(string) (string, error)) Machine {
	m := Machine{OS: runtime.GOOS, Has: func(p string) bool { _, err := lookPath(p); return err == nil }}
	if m.OS != "linux" {
		return m
	}
	f, err := os.Open("/etc/os-release")
	if err != nil {
		return m
	}
	defer f.Close()
	m.Distro, m.Like = parseOSRelease(bufio.NewScanner(f))
	return m
}

func parseOSRelease(lines *bufio.Scanner) (id string, like []string) {
	for lines.Scan() {
		key, value, ok := strings.Cut(strings.TrimSpace(lines.Text()), "=")
		if !ok {
			continue
		}
		value = strings.Trim(value, `"'`)
		switch key {
		case "ID":
			id = value
		case "ID_LIKE":
			like = strings.Fields(value)
		}
	}
	return id, like
}

const (
	docsOpenTofu  = "https://opentofu.org/docs/intro/install/"
	docsTerraform = "https://developer.hashicorp.com/terraform/install"
	docsHelm      = "https://helm.sh/docs/intro/install/"
)

// Docs is the publisher's install page for a program.
func Docs(program string) string {
	switch program {
	case "tofu":
		return docsOpenTofu
	case "terraform":
		return docsTerraform
	}
	return docsHelm
}

func unix(m Machine) bool   { return m.OS == "darwin" || m.OS == "linux" }
func debian(m Machine) bool { return m.OS == "linux" && m.has("apt-get") }
func rpm(m Machine) bool    { return m.OS == "linux" && (m.has("dnf") || m.has("yum")) }

// openTofuScript is OpenTofu's installer script, run the way its install
// pages say, with one install method.
func openTofuScript(method string) []string {
	return []string{
		"curl --proto '=https' --tlsv1.2 -fsSL https://get.opentofu.org/install-opentofu.sh -o install-opentofu.sh",
		"chmod +x install-opentofu.sh",
		"./install-opentofu.sh --install-method " + method,
		"rm -f install-opentofu.sh",
	}
}

// methods is every install method, most specific first for each program.
// Checked against the publishers' pages on 2026-12-02. Terraform's Homebrew
// method is HashiCorp's own tap: the `terraform` formula in Homebrew's core
// stopped at 1.5.7, below the floor.
var methods = []Method{
	// OpenTofu
	{ID: "brew", Program: "tofu", Label: "Homebrew", Docs: docsOpenTofu + "homebrew/",
		Lines: []string{"brew install opentofu"},
		needs: []string{"brew"}, when: unix},
	{ID: "winget", Program: "tofu", Label: "winget", Docs: docsOpenTofu + "windows/",
		Lines: []string{"winget install --exact --id=OpenTofu.Tofu"},
		needs: []string{"winget"}, when: func(m Machine) bool { return m.OS == "windows" }},
	{ID: "deb", Program: "tofu", Label: "apt (OpenTofu's installer script)", Docs: docsOpenTofu + "deb/", Sudo: true,
		Lines: openTofuScript("deb"), Note: "The script adds OpenTofu's package repository and installs the `tofu` package. It asks for your password.",
		needs: []string{"curl"}, when: debian},
	{ID: "rpm", Program: "tofu", Label: "dnf or yum (OpenTofu's installer script)", Docs: docsOpenTofu + "rpm/", Sudo: true,
		Lines: openTofuScript("rpm"), Note: "The script adds OpenTofu's package repository and installs the `tofu` package. It asks for your password.",
		needs: []string{"curl"}, when: rpm},
	{ID: "standalone", Program: "tofu", Label: "OpenTofu's installer script", Docs: docsOpenTofu + "standalone/", Sudo: true,
		Lines: openTofuScript("standalone"), Note: "The script checks what it downloads and needs `cosign` or `gpg` for that. It may ask for your password.",
		needs: []string{"curl"}, when: func(m Machine) bool { return unix(m) && (m.has("cosign") || m.has("gpg")) }},

	// Terraform
	{ID: "brew", Program: "terraform", Label: "Homebrew (HashiCorp's tap)", Docs: docsTerraform,
		Lines: []string{"brew tap hashicorp/tap", "brew install hashicorp/tap/terraform"},
		Note:  "This is HashiCorp's own tap. The `terraform` formula in Homebrew's core stopped at 1.5.7; if that one is installed, run `brew uninstall terraform` first.",
		needs: []string{"brew"}, when: unix},
	{ID: "apt", Program: "terraform", Label: "apt (HashiCorp's repository)", Docs: docsTerraform, Sudo: true,
		Lines: []string{
			"wget -O - https://apt.releases.hashicorp.com/gpg | sudo gpg --dearmor -o /usr/share/keyrings/hashicorp-archive-keyring.gpg",
			`echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/hashicorp-archive-keyring.gpg] https://apt.releases.hashicorp.com $(grep -oP '(?<=UBUNTU_CODENAME=).*' /etc/os-release || lsb_release -cs) main" | sudo tee /etc/apt/sources.list.d/hashicorp.list`,
			"sudo apt update && sudo apt install terraform",
		},
		needs: []string{"wget", "gpg", "sudo"}, when: debian},
	{ID: "dnf-fedora", Program: "terraform", Label: "dnf (HashiCorp's repository)", Docs: docsTerraform, Sudo: true,
		Lines: []string{
			"wget -O- https://rpm.releases.hashicorp.com/fedora/hashicorp.repo | sudo tee /etc/yum.repos.d/hashicorp.repo",
			"sudo dnf -y install terraform",
		},
		needs: []string{"wget", "dnf", "sudo"}, when: func(m Machine) bool { return m.OS == "linux" && m.Distro == "fedora" }},
	{ID: "yum-amazon", Program: "terraform", Label: "yum (HashiCorp's repository)", Docs: docsTerraform, Sudo: true,
		Lines: []string{
			"sudo yum install -y yum-utils shadow-utils",
			"sudo yum-config-manager --add-repo https://rpm.releases.hashicorp.com/AmazonLinux/hashicorp.repo",
			"sudo yum install terraform",
		},
		needs: []string{"yum", "sudo"}, when: func(m Machine) bool { return m.OS == "linux" && m.Distro == "amzn" }},
	{ID: "yum-rhel", Program: "terraform", Label: "yum (HashiCorp's repository)", Docs: docsTerraform, Sudo: true,
		Lines: []string{
			"sudo yum install -y yum-utils",
			"sudo yum-config-manager --add-repo https://rpm.releases.hashicorp.com/RHEL/hashicorp.repo",
			"sudo yum -y install terraform",
		},
		needs: []string{"yum", "sudo"}, when: func(m Machine) bool {
			return m.OS == "linux" && m.Distro != "fedora" && m.Distro != "amzn" && m.is("rhel", "centos")
		}},
	// HashiCorp's page gives Windows a download and no package manager.
	{ID: "download", Program: "terraform", Label: "HashiCorp's download page", Docs: docsTerraform,
		Note: "HashiCorp publishes no package-manager command for Windows. Download it from the page and put it on your PATH.",
		when: func(m Machine) bool { return m.OS == "windows" }},

	// Helm
	{ID: "brew", Program: "helm", Label: "Homebrew", Docs: docsHelm,
		Lines: []string{"brew install helm"},
		needs: []string{"brew"}, when: unix},
	{ID: "winget", Program: "helm", Label: "winget", Docs: docsHelm,
		Lines: []string{"winget install Helm.Helm"},
		needs: []string{"winget"}, when: func(m Machine) bool { return m.OS == "windows" }},
	{ID: "dnf", Program: "helm", Label: "dnf (Fedora's repository)", Docs: docsHelm, Sudo: true,
		Lines: []string{"sudo dnf install helm"},
		needs: []string{"dnf", "sudo"}, when: func(m Machine) bool { return m.OS == "linux" && m.Distro == "fedora" }},
	{ID: "script", Program: "helm", Label: "Helm's installer script", Docs: docsHelm, Sudo: true,
		Lines: []string{
			"curl -fsSL -o get_helm.sh https://raw.githubusercontent.com/helm/helm/main/scripts/get-helm-4",
			"chmod 700 get_helm.sh",
			"./get_helm.sh",
		},
		Note:  "The script installs the latest Helm 4 into /usr/local/bin and may ask for your password.",
		needs: []string{"curl"}, when: unix},
}

// Methods are the install methods for one program on a machine, the one to
// offer first at the front. A method whose package manager is not installed
// is left out. When nothing can be run here the result is one method with no
// lines, pointing at the publisher's page.
func Methods(program string, m Machine) []Method {
	var out []Method
	for _, method := range methods {
		if method.Program != program || !method.when(m) || !m.has(method.needs...) {
			continue
		}
		out = append(out, method)
	}
	if len(out) == 0 {
		out = append(out, Method{ID: "docs", Program: program, Label: "the publisher's instructions", Docs: Docs(program),
			Note: "No package manager Differently knows was found on this machine."})
	}
	return out
}

// FindMethod is the method with this ID among those offered on a machine.
func FindMethod(program, id string, m Machine) (Method, bool) {
	for _, method := range Methods(program, m) {
		if method.ID == id {
			return method, true
		}
	}
	return Method{}, false
}
