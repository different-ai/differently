package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/different-ai/differently/internal/dnsrecord"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/spf13/cobra"
)

// dnsPlan is what cloud dns prints with -o json: the plan, and what happens
// once its records resolve.
type dnsPlan struct {
	dnsrecord.Plan
	Next string `json:"next,omitempty"`
}

func cloudDNSCmd() *cobra.Command {
	parent := &cobra.Command{Use: "dns", Short: "Review and apply the records of a DNS entry from the setup file"}
	for _, action := range []string{"diff", "apply"} {
		var approved string
		short := "Compare a DNS entry's records with its provider"
		if action == "apply" {
			short = "Submit the reviewed DNS changes to their provider"
		}
		cmd := &cobra.Command{Use: action + " NAME", Short: short, Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			file, err := setupFilePath(cmd, "file")
			if err != nil {
				return err
			}
			m, err := manifest.Load(file)
			if err != nil {
				return err
			}
			s, ok := m.DNS[args[0]]
			if !ok {
				return fmt.Errorf("setup file has no dns entry %q", args[0])
			}
			ctx := cmd.Context()
			client, err := dnsrecord.Connect(ctx, s, toolRun)
			if err != nil {
				return err
			}
			var wants []dnsrecord.Want
			var waits []dnsrecord.Wait
			var next string
			switch {
			case s.Stack != "":
				r, err := stackDNSRecords(ctx, m, file, s.Stack)
				if errors.As(err, new(stackGone)) {
					return fmt.Errorf("%w\n%s", err, danglingWords(args[0], s))
				}
				if err != nil {
					return err
				}
				wants, waits, next = r.Wants, r.Waits, r.Next
			default:
				address := s.Address
				if s.IngressContext != "" {
					var state ingressState
					if err := state.readService(ctx, s.IngressContext); err != nil {
						return err
					}
					if !state.loadBalancer || state.Address == "" {
						return errors.New("ingress has no load balancer address; supply address for an independently reachable ingress")
					}
					if state.multipleAddresses {
						return errors.New("ingress has multiple addresses; set address to the one this DNS record should use")
					}
					address = state.Address
				}
				w, err := s.AddressWant(address)
				if err != nil {
					return err
				}
				wants = []dnsrecord.Want{w}
			}
			var p dnsrecord.Plan
			if action == "apply" {
				p, err = client.Apply(ctx, s, wants, waits, approved)
			} else {
				p, err = client.Plan(ctx, s, wants, waits)
			}
			if err != nil {
				return err
			}
			if flagOutput == "json" {
				return cloudJSON(cmd.OutOrStdout(), dnsPlan{Plan: p, Next: next})
			}
			printDNSPlan(cmd.OutOrStdout(), p)
			switch {
			case len(p.Changes) == 0:
				fmt.Fprintln(cmd.OutOrStdout(), "Nothing to write in this zone now: each record above under \"not written\" says why.")
			case p.Matches():
				fmt.Fprintln(cmd.OutOrStdout(), "Every record matches.")
			case action == "diff":
				fmt.Fprintf(cmd.OutOrStdout(), "Review the scope and values above, then use cloud dns apply %s --review %s with the same setup file.\n", args[0], p.Review)
			default:
				fmt.Fprintln(cmd.OutOrStdout(), "Provider accepted the DNS changes. Propagation and service reachability are separate checks.")
			}
			if next != "" && len(p.Changes) > 0 {
				fmt.Fprintln(cmd.OutOrStdout(), next)
			}
			return nil
		}}
		cmd.Flags().StringP("file", "f", defaultApplyFile, "version 2 setup file or folder")
		if action == "apply" {
			cmd.Flags().StringVar(&approved, "review", "", "review value printed by cloud dns diff")
		}
		parent.AddCommand(cmd)
	}
	return parent
}

// printDNSPlan prints the entry's scope, then each record as the provider
// has it and as the entry wants it, then what the entry does not write.
func printDNSPlan(w io.Writer, p dnsrecord.Plan) {
	scope, _ := json.Marshal(p.Spec)
	fmt.Fprintf(w, "%s\n", scope)
	for _, c := range p.Changes {
		before := c.Before
		if before == "" {
			before = "(absent)"
		}
		ttl := fmt.Sprintf(" (TTL %d)", c.TTL)
		if c.TTL == 0 {
			ttl = ""
		}
		after := c.After
		if c.AliasZone != "" {
			after += " in hosted zone " + c.AliasZone
		}
		fmt.Fprintf(w, "%s %s %s: %s → %s%s\n", c.Action, c.Host, c.Type, before, after, ttl)
		if c.Why != "" {
			fmt.Fprintf(w, "  %s\n", c.Why)
		}
	}
	for _, n := range p.Notes {
		fmt.Fprintf(w, "not written: %s\n", n)
	}
}
