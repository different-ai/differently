package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/prereq"
)

// The Terraform tool (`tofu` or `terraform`) and Helm are prerequisites: the
// person installs them, and Differently uses what is there. This file is the
// CLI's side of that: which Terraform tool to use, the check other commands
// make before they render or change anything, `differently tools`, and the
// lines `differently doctor` prints.

const terraformEnv = "DIFFERENTLY_TERRAFORM"

// flagInstallTools installs a missing prerequisite without asking. It exists
// for runs with no terminal, where nothing is installed otherwise.
var flagInstallTools bool

// toolRunner and toolInstaller are replaced in tests.
var (
	toolRunner    needs.Runner     = prereq.ExecRunner{}
	toolInstaller prereq.Installer = prereq.RunMethod
	toolMachine                    = func() prereq.Machine { return prereq.ThisMachine(toolRunner.LookPath) }
)

// cliTerraformTool is the person's Terraform tool: DIFFERENTLY_TERRAFORM,
// else the one `differently tools use` or an install saved, else "" for
// whichever is installed, tofu first. Pass it as needs.Engine.Tool.
func cliTerraformTool() string {
	if v := strings.TrimSpace(os.Getenv(terraformEnv)); v != "" {
		return v
	}
	return saved().Terraform
}

// rememberTerraformTool saves the choice in the CLI's settings. It never
// writes over a config file it could not read.
func rememberTerraformTool(program string) error {
	if !prereq.ValidPreference(program) {
		return fmt.Errorf("%q is not a Terraform tool: use tofu or terraform", program)
	}
	f, err := readSaved()
	if err != nil {
		return err
	}
	if f.Terraform == program {
		return nil
	}
	f.Terraform = program
	return save(f)
}

// requireTool is what a command calls before it renders or applies anything
// that needs the Terraform tool (kind prereq.Terraform) or Helm (kind
// prereq.Helm). purpose finishes "… is not installed, and X needs it".
//
// Installed and new enough: it returns the program to use and prints
// nothing. Missing or too old: at a terminal it shows the exact install
// command and asks; anywhere else it refuses with that command, unless
// --install-tools was given. The returned Status.Program is "tofu",
// "terraform" or "helm".
func requireTool(ctx context.Context, cmd *cobra.Command, kind, purpose string) (prereq.Status, error) {
	in := cmd.InOrStdin()
	out := cmd.ErrOrStderr()
	machine := toolMachine()
	return prereq.Require(ctx, prereq.Options{
		Kind: kind, Purpose: purpose, Prefer: cliTerraformTool(),
		Interactive: isTerminal(in) && isTerminal(out),
		In:          in, Out: out,
		Install: flagInstallTools, InstallFlag: "--install-tools",
		Chosen: rememberTerraformTool,
		Run:    toolRunner, Machine: &machine, Installer: toolInstaller,
	})
}

func isTerminal(v any) bool {
	f, ok := v.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// toolReport is what `differently tools -o json` and the local console show.
type toolReport struct {
	// Terraform is the saved or DIFFERENTLY_TERRAFORM choice, "" for none.
	Terraform string `json:"terraform"`
	// InUse is the Terraform tool a command would run now, "" when none is
	// installed and new enough.
	InUse string       `json:"inUse"`
	Tools []toolStatus `json:"tools"`
}

type toolStatus struct {
	prereq.Status
	// Methods are the official ways to install it on this machine, the one
	// offered first at the front.
	Methods []prereq.Method `json:"methods"`
}

func toolsReport(ctx context.Context) toolReport {
	machine := toolMachine()
	statuses := prereq.CheckAll(ctx, toolRunner)
	report := toolReport{Terraform: cliTerraformTool()}
	if prereq.ValidPreference(report.Terraform) {
		if s, ok := prereq.Pick(statuses, prereq.Terraform, report.Terraform); ok {
			report.InUse = s.Program
		}
	}
	for _, s := range statuses {
		report.Tools = append(report.Tools, toolStatus{Status: s, Methods: prereq.Methods(s.Program, machine)})
	}
	return report
}

// printToolChecks writes doctor's lines for the prerequisites. A missing
// program is not a failure or a warning ("[--  ]"): only stacks, clusters
// and deployments need them. One that is too old, or chosen and missing, is
// a warning.
func printToolChecks(out io.Writer, r toolReport) {
	if !prereq.ValidPreference(r.Terraform) {
		fmt.Fprintf(out, "[warn] %s=%s is not a Terraform tool: use tofu or terraform\n", terraformEnv, r.Terraform)
	}
	var terraform []toolStatus
	for _, t := range r.Tools {
		if t.Program != "helm" {
			terraform = append(terraform, t)
			continue
		}
		printToolLine(out, t, "", "deploying an application")
	}
	anyFound := false
	for _, t := range terraform {
		anyFound = anyFound || t.Found
	}
	if !anyFound {
		fmt.Fprintf(out, "[--  ] neither tofu nor terraform is installed (only a stack with a managed need wants one, %s or later)\n", needs.ToolFloor)
		for _, t := range terraform {
			printInstall(out, t)
		}
		return
	}
	for _, t := range terraform {
		if !t.Found {
			continue
		}
		note := ""
		switch {
		case t.Program == r.InUse && r.Terraform == t.Program:
			note = ", the one in use (your choice)"
		case t.Program == r.InUse:
			note = ", the one in use"
		}
		printToolLine(out, t, note, "a stack with a managed need")
	}
	if r.InUse == "" && r.Terraform != "" && prereq.ValidPreference(r.Terraform) {
		for _, t := range terraform {
			if t.Program == r.Terraform && !t.Found {
				fmt.Fprintf(out, "[warn] %s is your choice and is not installed\n", t.Program)
				printInstall(out, t)
			}
		}
	}
}

func printToolLine(out io.Writer, t toolStatus, note, purpose string) {
	switch {
	case t.OK:
		fmt.Fprintf(out, "[ok  ] %s %s at %s (%s or later is supported)%s\n", t.Program, t.Version, t.Path, t.Floor, note)
	case t.Found:
		fmt.Fprintf(out, "[warn] %s at %s: %s\n", t.Program, t.Path, t.Problem)
		printInstall(out, t)
	default:
		fmt.Fprintf(out, "[--  ] %s is not installed (only %s wants it, %s or later)\n", t.Program, purpose, t.Floor)
		printInstall(out, t)
	}
}

func printInstall(out io.Writer, t toolStatus) {
	m := t.Methods[0]
	if !m.Runnable() {
		fmt.Fprintf(out, "       install %s: %s\n", t.Product, m.Docs)
		return
	}
	fmt.Fprintf(out, "       install %s with %s, or run `differently tools install %s`:\n", t.Product, m.Label, t.Program)
	for _, line := range m.Lines {
		fmt.Fprintf(out, "         %s\n", line)
	}
}

func toolsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tools",
		Short: "Show the programs Differently needs installed beside it: tofu or terraform, and helm",
		Long: `Differently creates cloud resources with OpenTofu or Terraform and deploys
applications with Helm. It uses the ones installed on this machine and never
downloads or ships them.

  differently tools                    what is installed, and how to install what is not
  differently tools install tofu       show the install command, and run it after a yes
  differently tools use terraform      choose the Terraform tool when both are installed`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			report := toolsReport(cmd.Context())
			if flagOutput == "json" {
				return writeJSON(cmd.OutOrStdout(), report)
			}
			printToolChecks(cmd.OutOrStdout(), report)
			return nil
		},
	}
	var yes bool
	var method string
	install := &cobra.Command{
		Use:       "install tofu|terraform|helm",
		Short:     "Show the official install command for this machine, and run it after a yes",
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{"tofu", "terraform", "helm"},
		RunE: func(cmd *cobra.Command, args []string) error {
			program := args[0]
			if program != "tofu" && program != "terraform" && program != "helm" {
				return fmt.Errorf("install tofu, terraform or helm")
			}
			out := cmd.ErrOrStderr()
			machine := toolMachine()
			m := prereq.Methods(program, machine)[0]
			if method != "" {
				found, ok := prereq.FindMethod(program, method, machine)
				if !ok {
					var ids []string
					for _, o := range prereq.Methods(program, machine) {
						ids = append(ids, o.ID)
					}
					return fmt.Errorf("no method %q for %s on this machine: choose from %s", method, program, strings.Join(ids, ", "))
				}
				m = found
			}
			if !m.Runnable() {
				return &prereq.Refusal{Message: fmt.Sprintf("There is no install command for %s on this machine.", prereq.Product(program)), Fix: "Follow " + m.Docs + "."}
			}
			// The command itself goes to stdout, so it can be read or piped.
			fmt.Fprintf(out, "Install %s with %s (%s):\n\n", prereq.Product(program), m.Label, m.Docs)
			fmt.Fprintln(cmd.OutOrStdout(), m.Command())
			fmt.Fprintln(out)
			if m.Note != "" {
				fmt.Fprintln(out, m.Note)
			}
			in := cmd.InOrStdin()
			switch {
			case yes:
			case isTerminal(in) && isTerminal(out):
				fmt.Fprint(out, "Run it now? [y/N] ")
				var answer string
				_, _ = fmt.Fscanln(in, &answer)
				if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
					return nil
				}
			default:
				return &prereq.Refusal{Message: "Nothing was installed: there is no terminal to ask at.", Fix: "Run the command above yourself, or run this again with --yes."}
			}
			if err := toolInstaller(cmd.Context(), m, in, out); err != nil {
				return err
			}
			s := prereq.Check(cmd.Context(), toolRunner, program)
			if !s.OK {
				problem := "is still not on the PATH"
				if s.Found {
					problem = "on the PATH is still " + s.Version + " (" + s.Path + ")"
				}
				return &prereq.Refusal{Message: fmt.Sprintf("The install ran, and `%s` %s.", program, problem), Fix: "Open a new terminal so the PATH is read again, then check with `differently doctor`."}
			}
			fmt.Fprintf(out, "%s is installed (%s).\n", s, s.Path)
			if program == "helm" {
				return nil
			}
			if err := rememberTerraformTool(program); err != nil {
				return err
			}
			fmt.Fprintf(out, "Differently will use `%s` (saved to %s).\n", program, configPath())
			return nil
		},
	}
	install.Flags().BoolVar(&yes, "yes", false, "run the command without asking")
	install.Flags().StringVar(&method, "method", "", "the install method's ID, from `differently tools -o json` (default: the first one offered)")
	use := &cobra.Command{
		Use:       "use tofu|terraform|any",
		Short:     "Choose the Terraform tool Differently runs (any: whichever is installed, tofu first)",
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{"tofu", "terraform", "any"},
		RunE: func(cmd *cobra.Command, args []string) error {
			program := args[0]
			if program == "any" {
				program = ""
			}
			if err := rememberTerraformTool(program); err != nil {
				return err
			}
			out := cmd.ErrOrStderr()
			if program == "" {
				fmt.Fprintf(out, "Differently will use whichever of tofu and terraform is installed, tofu first (saved to %s).\n", configPath())
				return nil
			}
			fmt.Fprintf(out, "Differently will use `%s` (saved to %s).\n", program, configPath())
			if v := os.Getenv(terraformEnv); v != "" && v != program {
				fmt.Fprintf(out, "%s=%s is set and wins over this.\n", terraformEnv, v)
			}
			if s := prereq.Check(cmd.Context(), toolRunner, program); !s.OK {
				fmt.Fprintf(out, "It is not installed and new enough yet: `differently tools install %s`.\n", program)
			}
			fmt.Fprintln(out, "A target whose state the other tool wrote keeps needing that tool: the two do not share a state format.")
			return nil
		},
	}
	cmd.AddCommand(install, use)
	return cmd
}
