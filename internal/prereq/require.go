package prereq

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/different-ai/differently/internal/needs"
)

// Options are how Require checks, asks and installs.
type Options struct {
	// Kind is Terraform or Helm.
	Kind string
	// Purpose finishes "… is not installed, and X needs it": "a stack with a
	// managed need", "deploying an application".
	Purpose string
	// Prefer is the person's Terraform tool: "tofu", "terraform" or "".
	Prefer string

	// Interactive says a person is at In and Out and can answer.
	Interactive bool
	In          io.Reader
	Out         io.Writer
	// Install installs without asking. It is the explicit flag
	// (`--install-tools`) for runs with no terminal; nothing is installed
	// without a terminal unless it is set.
	Install bool
	// InstallFlag is how the refusal names that flag.
	InstallFlag string

	// Chosen is told which Terraform tool was installed or picked, so the
	// CLI can remember it.
	Chosen func(program string) error

	// Run, Machine and Installer are replaced in tests.
	Run       needs.Runner
	Machine   *Machine
	Installer Installer
}

// Installer runs one install method. out receives what it prints.
type Installer func(ctx context.Context, m Method, in io.Reader, out io.Writer) error

// RunMethod runs a method's lines for real, in an empty temporary directory
// that is removed afterwards. Unix runs them with `sh -e`, stopping at the
// first failure; Windows runs each line as one program and its arguments.
func RunMethod(ctx context.Context, m Method, in io.Reader, out io.Writer) error {
	if !m.Runnable() {
		return fmt.Errorf("there is nothing to run for %s here: see %s", Product(m.Program), m.Docs)
	}
	dir, err := os.MkdirTemp("", "differently-install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	run := func(name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = dir, in, out, out
		return cmd.Run()
	}
	if runtime.GOOS == "windows" {
		for _, line := range m.Lines {
			f := strings.Fields(line)
			if err := run(f[0], f[1:]...); err != nil {
				return fmt.Errorf("%s: %w", line, err)
			}
		}
		return nil
	}
	if err := run("sh", "-e", "-c", m.Command()); err != nil {
		return fmt.Errorf("the install did not finish: %w", err)
	}
	return nil
}

// Require makes sure a prerequisite is installed and new enough before
// anything is rendered or changed, and returns the program to use.
//
// When it is missing or too old, a person at a terminal is shown the exact
// install command and asked; with no terminal the command is printed in the
// refusal and nothing is installed unless Install is set. After an install
// the version is checked again.
func Require(ctx context.Context, o Options) (Status, error) {
	if o.Run == nil {
		o.Run = ExecRunner{}
	}
	if o.Out == nil {
		o.Out = io.Discard
	}
	if o.Installer == nil {
		o.Installer = RunMethod
	}
	if o.InstallFlag == "" {
		o.InstallFlag = "--install-tools"
	}
	if !ValidPreference(o.Prefer) {
		return Status{}, &Refusal{Message: fmt.Sprintf("%q is not a Terraform tool.", o.Prefer), Fix: "Use tofu or terraform."}
	}
	machine := o.Machine
	if machine == nil {
		m := ThisMachine(o.Run.LookPath)
		machine = &m
	}
	check := func() ([]Status, Status, bool) {
		var all []Status
		for _, p := range Programs(o.Kind) {
			all = append(all, Check(ctx, o.Run, p))
		}
		picked, ok := Pick(all, o.Kind, o.Prefer)
		return all, picked, ok
	}
	all, picked, ok := check()
	if ok {
		return picked, nil
	}

	// What is wrong, and which programs would put it right.
	candidates := []string{picked.Program}
	message := ""
	purpose := o.Purpose
	if purpose == "" {
		purpose = "this"
	}
	switch {
	case picked.Found && picked.Version == "":
		message = fmt.Sprintf("`%s` is installed at %s, but %s.", picked.Program, picked.Path, picked.Problem)
	case picked.Found:
		message = fmt.Sprintf("%s is installed, and %s needs %s or later.", picked, purpose, picked.Floor)
	case o.Kind == Terraform && o.Prefer == "":
		candidates = Programs(Terraform)
		message = fmt.Sprintf("Neither `tofu` nor `terraform` is installed, and %s needs one of them, %s or later.", purpose, needs.ToolFloor)
	default:
		message = fmt.Sprintf("`%s` is not installed, and %s needs it, %s or later.", picked.Program, purpose, picked.Floor)
	}
	// Another Terraform tool that is already good enough is the quicker fix.
	other := ""
	for _, s := range all {
		if s.OK && s.Program != picked.Program {
			other = s.Program
		}
	}

	offers := map[string]Method{}
	for _, p := range candidates {
		offers[p] = Methods(p, *machine)[0]
	}
	refusal := func() *Refusal {
		var fix strings.Builder
		if other != "" {
			fmt.Fprintf(&fix, "%s is installed: choose it with `differently tools use %s`. Or install", Product(other), other)
		} else {
			fix.WriteString("Install")
		}
		for i, p := range candidates {
			if i > 0 {
				fix.WriteString(", or")
			}
			m := offers[p]
			if m.Runnable() {
				fmt.Fprintf(&fix, " %s with %s:\n\n%s\n\n", Product(p), m.Label, indent(m.Command()))
			} else {
				fmt.Fprintf(&fix, " %s from %s", Product(p), m.Docs)
			}
		}
		text := strings.TrimRight(fix.String(), "\n")
		if anyRunnable(offers) {
			text += fmt.Sprintf("\n\nRun again in a terminal to be asked, or with %s to run it now.", o.InstallFlag)
		} else {
			text += "."
		}
		return &Refusal{Message: message, Fix: text}
	}

	program := candidates[0]
	switch {
	case o.Interactive:
		in := bufio.NewReader(o.In)
		fmt.Fprintln(o.Out, message)
		if other != "" {
			fmt.Fprintf(o.Out, "%s is installed and new enough: `differently tools use %s` chooses it.\n", Product(other), other)
		}
		if len(candidates) > 1 {
			for i, p := range candidates {
				fmt.Fprintf(o.Out, "  %d) %s (%s)\n", i+1, Product(p), offers[p].Label)
			}
			answer := ask(in, o.Out, "Install which? [1/2, or n for neither] ")
			switch answer {
			case "1", "tofu", "opentofu":
				program = candidates[0]
			case "2", "terraform":
				program = candidates[1]
			default:
				return picked, refusal()
			}
		}
		m := offers[program]
		if !m.Runnable() {
			return picked, refusal()
		}
		showMethod(o.Out, m)
		if a := ask(in, o.Out, "Run it now? [y/N] "); a != "y" && a != "yes" {
			return picked, refusal()
		}
	case o.Install:
		if len(candidates) > 1 {
			return picked, &Refusal{Message: message, Fix: fmt.Sprintf("Say which to install: set DIFFERENTLY_TERRAFORM=tofu or DIFFERENTLY_TERRAFORM=terraform with %s.", o.InstallFlag)}
		}
		if !offers[program].Runnable() {
			return picked, refusal()
		}
		fmt.Fprintln(o.Out, message)
		showMethod(o.Out, offers[program])
	default:
		return picked, refusal()
	}

	if err := o.Installer(ctx, offers[program], o.In, o.Out); err != nil {
		return picked, err
	}
	prefer := o.Prefer
	if o.Kind == Terraform {
		prefer = program
	}
	o.Prefer = prefer
	_, picked, ok = check()
	if !ok {
		fix := "Open a new terminal so the PATH is read again, then check with `differently doctor`."
		if picked.Found {
			fix = fmt.Sprintf("`%s` on the PATH is still %s. Remove the older one, or put the new one first on the PATH.", picked.Path, picked.Version)
		}
		return picked, &Refusal{Message: fmt.Sprintf("The install ran, and `%s` %s or later is still not found.", program, Floor(program)), Fix: fix}
	}
	fmt.Fprintf(o.Out, "%s is installed (%s).\n", picked, picked.Path)
	if o.Kind == Terraform && o.Chosen != nil {
		if err := o.Chosen(program); err != nil {
			fmt.Fprintf(o.Out, "Could not remember %s as the Terraform tool: %v\n", program, err)
		}
	}
	return picked, nil
}

func anyRunnable(offers map[string]Method) bool {
	for _, m := range offers {
		if m.Runnable() {
			return true
		}
	}
	return false
}

func showMethod(out io.Writer, m Method) {
	fmt.Fprintf(out, "\nInstall %s with %s (%s):\n\n%s\n\n", Product(m.Program), m.Label, m.Docs, indent(m.Command()))
	if m.Note != "" {
		fmt.Fprintln(out, m.Note)
	}
}

func ask(in *bufio.Reader, out io.Writer, prompt string) string {
	fmt.Fprint(out, prompt)
	line, _ := in.ReadString('\n')
	return strings.ToLower(strings.TrimSpace(line))
}

func indent(s string) string {
	return "  " + strings.ReplaceAll(s, "\n", "\n  ")
}
