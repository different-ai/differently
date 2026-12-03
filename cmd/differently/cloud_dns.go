package main

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/different-ai/differently/internal/dnsrecord"
	"github.com/different-ai/differently/internal/manifest"
	"github.com/spf13/cobra"
)

func cloudDNSCmd() *cobra.Command {
	parent := &cobra.Command{Use: "dns", Short: "Review and apply DNS records from the setup file"}
	for _, action := range []string{"diff", "apply"} {
		var approved string
		short := "Compare one DNS record with its provider"
		if action == "apply" {
			short = "Submit the reviewed DNS change to its provider"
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
				s.Address = state.Address
			}
			var p dnsrecord.Plan
			if action == "apply" {
				p, err = client.Apply(ctx, s, approved)
			} else {
				p, err = client.Plan(ctx, s)
			}
			if err != nil {
				return err
			}
			if flagOutput == "json" {
				return cloudJSON(cmd.OutOrStdout(), p)
			}
			scope, _ := json.Marshal(p.Spec)
			before := p.Before
			if before == "" {
				before = "(absent)"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\n%s %s %s: %s → %s (TTL %d)\n", scope, p.Action, s.Host, p.Type, before, p.After, p.TTL)
			if p.Action != "matches" {
				if action == "diff" {
					fmt.Fprintf(cmd.OutOrStdout(), "Review the scope and values above, then use cloud dns apply %s --review %s with the same setup file.\n", args[0], p.Review)
				} else {
					fmt.Fprintln(cmd.OutOrStdout(), "Provider accepted the DNS change. Propagation and service reachability are separate checks.")
				}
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
