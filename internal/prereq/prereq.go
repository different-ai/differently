// Package prereq checks the programs Differently needs installed beside it
// and offers to install them: the Terraform tool (`tofu` or `terraform`) and
// Helm. Differently never downloads, ships or redistributes any of them. An
// install is the platform's package manager or the publisher's own
// installer, shown first and run only when the person says so.
//
// Which Terraform tool is installed, and whether it is new enough, is
// decided by internal/needs (needs.CheckTool); this package adds Helm, the
// install methods and the offer.
package prereq

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/different-ai/differently/internal/needs"
)

// Kinds of prerequisite. Terraform is either program; Helm is one.
const (
	Terraform = "terraform"
	Helm      = "helm"
)

// HelmFloor is the oldest Helm the charts work with
// (docs/deploy/prerequisites.md). Helm 4 is supported.
const HelmFloor = "3.8.0"

// Product is the name people know a program by.
func Product(program string) string {
	switch program {
	case "tofu":
		return "OpenTofu"
	case "terraform":
		return "Terraform"
	case "helm":
		return "Helm"
	}
	return program
}

// Floor is the oldest supported version of a program.
func Floor(program string) string {
	if program == "helm" {
		return HelmFloor
	}
	return needs.ToolFloor
}

// Programs are the programs that satisfy a kind, in the order they are tried.
func Programs(kind string) []string {
	if kind == Helm {
		return []string{"helm"}
	}
	return []string{"tofu", "terraform"}
}

// Status is one program on this machine.
type Status struct {
	Program string `json:"program"` // tofu, terraform or helm
	Product string `json:"product"`
	Found   bool   `json:"found"`
	Version string `json:"version,omitempty"`
	Path    string `json:"path,omitempty"`
	Floor   string `json:"floor"`
	// OK is found and at least Floor.
	OK bool `json:"ok"`
	// Problem says why it is not OK, or that its version could not be read.
	Problem string `json:"problem,omitempty"`
}

func (s Status) String() string { return s.Product + " " + s.Version }

// ExecRunner runs real programs, for callers that have no runner of their own.
type ExecRunner struct{}

func (ExecRunner) LookPath(name string) (string, error) { return exec.LookPath(name) }

func (ExecRunner) Run(ctx context.Context, c needs.Command) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Dir = c.Dir
	cmd.Env = append(os.Environ(), c.Env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// Check reports one program: tofu, terraform or helm.
func Check(ctx context.Context, run needs.Runner, program string) Status {
	if run == nil {
		run = ExecRunner{}
	}
	s := Status{Program: program, Product: Product(program), Floor: Floor(program)}
	if program == "helm" {
		return checkHelm(ctx, run, s)
	}
	info, err := needs.CheckTool(ctx, run, program)
	s.Version, s.Path = info.Version, info.Path
	s.Found = info.Name != ""
	switch {
	case err == nil:
		s.OK = true
	case s.Found:
		s.Problem = fmt.Sprintf("%s is older than %s", s, s.Floor)
	default:
		if _, lookErr := run.LookPath(program); lookErr == nil {
			// On the PATH, and it would not say its version.
			s.Found, s.Problem = true, err.Error()
		}
	}
	return s
}

func checkHelm(ctx context.Context, run needs.Runner, s Status) Status {
	path, err := run.LookPath("helm")
	if err != nil {
		return s
	}
	s.Found, s.Path = true, path
	stdout, _, err := run.Run(ctx, needs.Command{Name: "helm", Args: []string{"version", "--template", "{{.Version}}"}})
	s.Version = strings.TrimPrefix(strings.TrimSpace(string(stdout)), "v")
	if err != nil || s.Version == "" {
		s.Problem = "`helm version` did not say its version"
		return s
	}
	if versionLess(s.Version, s.Floor) {
		s.Problem = fmt.Sprintf("%s is older than %s", s, s.Floor)
		return s
	}
	s.OK = true
	return s
}

// CheckAll reports every program of every kind: tofu, terraform, helm.
func CheckAll(ctx context.Context, run needs.Runner) []Status {
	var out []Status
	for _, kind := range []string{Terraform, Helm} {
		for _, p := range Programs(kind) {
			out = append(out, Check(ctx, run, p))
		}
	}
	return out
}

// ValidPreference reports whether s names a Terraform tool, or is empty.
func ValidPreference(s string) bool { return s == "" || s == "tofu" || s == "terraform" }

// Pick chooses the program of a kind to use from what Check found. For the
// Terraform tool, prefer ("tofu", "terraform" or "") is the person's choice;
// without one the first that is installed is taken, tofu first, exactly as
// needs.CheckTool does. ok is false when none is installed and new enough;
// the Status then is the one to complain about (Found false when none is
// installed at all).
func Pick(statuses []Status, kind, prefer string) (Status, bool) {
	var first *Status
	for i := range statuses {
		s := &statuses[i]
		if !contains(Programs(kind), s.Program) || (kind == Terraform && prefer != "" && s.Program != prefer) {
			continue
		}
		if s.Found {
			return *s, s.OK
		}
		if first == nil {
			first = s
		}
	}
	if first == nil {
		p := Programs(kind)[0]
		if kind == Terraform && prefer != "" {
			p = prefer
		}
		return Status{Program: p, Product: Product(p), Floor: Floor(p)}, false
	}
	return *first, false
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// versionLess compares dotted versions by their first three numbers; a
// pre-release suffix is ignored.
func versionLess(a, b string) bool {
	pa, pb := versionParts(a), versionParts(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			return pa[i] < pb[i]
		}
	}
	return false
}

func versionParts(v string) [3]int {
	var out [3]int
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	for i, p := range strings.SplitN(v, ".", 3) {
		out[i], _ = strconv.Atoi(p)
	}
	return out
}

// Refusal is what Require returns when a prerequisite is missing and was not
// installed: what is wrong and the one thing to do about it. It is a
// needs.Refusal, so callers that already print those need nothing new.
type Refusal = needs.Refusal

// IsRefusal reports whether err is a missing prerequisite a person can fix.
func IsRefusal(err error) bool {
	var r *Refusal
	return errors.As(err, &r)
}
