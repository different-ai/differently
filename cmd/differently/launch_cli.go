package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/pkg/api"
	"github.com/different-ai/differently/pkg/client"
)

type launchLink struct {
	Label string `json:"label"`
	Kind  string `json:"kind"`
	URL   string `json:"url,omitempty"`
	Error string `json:"error,omitempty"`
}

type launchResult struct {
	Sandbox api.Sandbox  `json:"sandbox"`
	Links   []launchLink `json:"links,omitempty"`
	Prompt  string       `json:"prompt"`
}

func connectLaunch(ctx context.Context, c *client.Client, sb api.Sandbox, ports []launchPort) (launchResult, error) {
	result := launchResult{Sandbox: sb, Prompt: launchPrompt(c.BaseURL, sb.ID, ports)}
	if len(ports) > 2 {
		return result, fmt.Errorf("choose up to one application port and one desktop port")
	}
	for _, p := range ports {
		if err := p.validate(); err != nil {
			return result, err
		}
	}
	if sb.Status != api.StatusRunning {
		return result, nil
	}
	// Two interfaces can share a port. Some providers mint a new address on
	// each exposure, so use the same address for both.
	addresses := map[int]api.PortURL{}
	for _, p := range ports {
		link := launchLink{Label: fmt.Sprintf("%s (port %d)", p.label(), p.Port), Kind: p.Kind}
		address, ok := addresses[p.Port]
		var err error
		if !ok {
			address, err = c.ExposePort(ctx, sb.ID, p.Port)
			if err == nil {
				addresses[p.Port] = address
			}
		}
		if err == nil {
			link.URL, err = p.address(address.URL)
		}
		if err != nil {
			link.Error = err.Error()
		}
		result.Links = append(result.Links, link)
	}
	return result, nil
}

func sandboxLaunchCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "launch",
		Aliases: []string{"wizard"},
		Short:   "Launch a sandbox with an interactive guide",
		Long:    "Choose a connected execution pool, configure a sandbox and review placement before starting it. To use the browser wizard, run differently console and choose Sandboxes, then Create sandbox.",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s := load()
			return runLaunch(cmd.Context(), client.New(s.URL, s.APIKey), s.Project, cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr(), flagOutput == "json")
		},
	}
}

// askField keeps invalid entries on the same step. EOF cancels the wizard.
func askField(in *bufio.Scanner, out io.Writer, f launchField) (string, error) {
	fmt.Fprintln(out, "\n"+f.Label)
	if f.Help != "" {
		fmt.Fprintln(out, f.Help)
	}
	def := f.Default
	if len(f.Choices) > 0 {
		def = "1"
		for i, o := range f.Choices {
			fmt.Fprintf(out, "  %d. %s\n", i+1, o.Label)
			if o.Value == f.Default {
				def = strconv.Itoa(i + 1)
			}
		}
	}
	for {
		if def != "" {
			fmt.Fprintf(out, "[%s] ", def)
		}
		fmt.Fprint(out, "> ")
		if !in.Scan() {
			if err := in.Err(); err != nil {
				return "", err
			}
			return "", io.EOF
		}
		value := strings.TrimSpace(in.Text())
		if value == "" {
			value = def
		}
		if len(f.Choices) > 0 {
			n, err := strconv.Atoi(value)
			if err == nil && n >= 1 && n <= len(f.Choices) {
				return f.Choices[n-1].Value, nil
			}
			fmt.Fprintln(out, "Enter one of the listed numbers.")
			continue
		}
		if f.Max > 0 && value != "" {
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > f.Max {
				fmt.Fprintf(out, "Enter an integer from 1 to %d.\n", f.Max)
				continue
			}
		}
		return value, nil
	}
}

func runLaunch(ctx context.Context, c *client.Client, project string, input io.Reader, out, progress io.Writer, asJSON bool) error {
	cat, err := launchInventory(ctx, c, project)
	if err != nil {
		return err
	}
	in := bufio.NewScanner(input)
	d := launchDraft{}
	fmt.Fprintln(progress, "Launch a sandbox")
	ask := func(fields []launchField) error {
		for _, f := range fields {
			if f.DesktopOnly && d["desktop"] == "" {
				continue
			}
			v, err := askField(in, progress, f)
			if err != nil {
				return err
			}
			d[f.Name] = v
		}
		return nil
	}
	if err := ask(cat.Destination); err != nil {
		return err
	}
	if err := ask(cat.Configure[d["pool"]]); err != nil {
		return err
	}
	review, err := reviewLaunch(ctx, c, d)
	if err != nil {
		return err
	}
	fmt.Fprintln(progress, "\nReview launch")
	for _, f := range review.Facts {
		fmt.Fprintf(progress, "  %s: %s\n", f.Label, f.Value)
	}
	fmt.Fprintln(progress, review.Outcome)
	if !review.Accepted {
		return fmt.Errorf("sandbox was not accepted by placement")
	}
	fmt.Fprint(progress, "Start this sandbox? [y/N] ")
	if !in.Scan() {
		return in.Err()
	}
	if answer := strings.ToLower(strings.TrimSpace(in.Text())); answer != "y" && answer != "yes" {
		fmt.Fprintln(progress, "Cancelled.")
		return nil
	}
	sb, err := c.CreateSandbox(ctx, review.Request, false)
	if err != nil {
		return err
	}
	fmt.Fprintf(progress, "Sandbox %s accepted. Check it any time with differently sandbox get %s.\n", sb.ID, sb.ID)
	if sb.Status != api.StatusRunning {
		sb, err = c.WaitSandbox(ctx, sb.ID, api.StatusRunning, 5*time.Minute)
		if err != nil {
			return err
		}
	}
	result, err := connectLaunch(ctx, c, sb, review.Ports)
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSON(out, result)
	}
	fmt.Fprintf(out, "\n%s is %s on %s.\n", sb.ID, sb.Status, sb.Pool)
	for _, l := range result.Links {
		if l.Error != "" {
			fmt.Fprintf(out, "%s: %s\n", l.Label, l.Error)
		} else {
			fmt.Fprintf(out, "%s: %s\n", l.Label, l.URL)
		}
	}
	fmt.Fprintln(out, "\nAgent prompt\n"+result.Prompt)
	return nil
}
