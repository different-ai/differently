package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"strings"

	"github.com/different-ai/differently/internal/cloudadmin"
	"github.com/spf13/cobra"
)

const maxDefinitionBytes = 8 << 20

func cloudJSON(w io.Writer, data any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(data)
}

func cloudCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "cloud", Short: "Create clusters from differently.yaml and give them ingress, inspect cloud resources and publish secret versions using local cloud sign-ins"}
	var export bool
	var compare string
	inventory := &cobra.Command{Use: "inventory", Short: "Find Differently infrastructure in accessible Azure subscriptions, the AWS account and Google Cloud projects", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var desired cloudadmin.Definition
			if compare != "" {
				f, err := os.Open(compare)
				if err != nil {
					return err
				}
				defer f.Close()
				if err = decodeDefinition(f, &desired); err != nil {
					return err
				}
			}
			report := cloudadmin.New().Scan(cmd.Context())
			out := cmd.OutOrStdout()
			if export {
				return cloudJSON(out, report.Definition())
			}
			if compare != "" {
				changes, err := desired.Compare(report)
				if err != nil {
					return err
				}
				if flagOutput == "json" {
					return cloudJSON(out, map[string]any{"inventory": report, "differences": changes})
				}
				for _, d := range changes {
					fmt.Fprintf(out, "%s  %s  %s  %s  %s\n", d.Status, d.Provider, d.Scope, d.ID, strings.Join(d.Details, ", "))
				}
				fmt.Fprintf(out, "%d differences in this scan.\n", len(changes))
			} else {
				if flagOutput == "json" {
					return cloudJSON(out, report)
				}
				rows := [][]string{}
				for _, r := range report.Resources {
					rows = append(rows, []string{r.Provider, r.Scope, r.Name, r.Kind, r.Region, r.State, r.Evidence})
				}
				tableTo(out, "CLOUD\tSCOPE\tRESOURCE\tTYPE\tLOCATION\tSTATE\tOWNERSHIP", rows)
				fmt.Fprintf(out, "%d resources found.\n", len(rows))
			}
			for _, c := range report.Coverage {
				status := c.Problem
				if status == "" {
					status = "Scanned"
				}
				fmt.Fprintln(out, c.Provider, c.Scope, status)
			}
			return nil
		}}
	inventory.Flags().BoolVar(&export, "export", false, "print a portable JSON definition of resources with ownership metadata, including scan coverage")
	inventory.Flags().StringVar(&compare, "compare", "", "compare a JSON definition file against a fresh inventory")
	inventory.MarkFlagsMutuallyExclusive("export", "compare")
	var req cloudadmin.PublishRequest
	var fromFile string
	secrets := &cobra.Command{Use: "secrets", Short: "Manage cloud secret versions"}
	publish := &cobra.Command{Use: "publish NAME", Short: "Send a UTF-8 secret from standard input or a file to the selected destinations", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			in := cmd.InOrStdin()
			if fromFile != "" {
				f, err := os.Open(fromFile)
				if err != nil {
					return err
				}
				defer f.Close()
				in = f
			} else if f, ok := in.(*os.File); ok {
				if info, err := f.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
					return errors.New("use the Cloud secrets form, pipe a value, or pass --from-file")
				}
			}
			b, err := io.ReadAll(io.LimitReader(in, cloudadmin.MaxSecretBytes+1))
			if err != nil {
				return errors.New("could not read secret value")
			}
			req.Name = args[0]
			payload := req
			payload.Value = string(b)
			receipts, err := cloudadmin.New().Publish(cmd.Context(), payload)
			if err != nil {
				return err
			}
			if flagOutput == "json" {
				if err = cloudJSON(cmd.OutOrStdout(), receipts); err != nil {
					return err
				}
			} else {
				rows := [][]string{}
				for _, r := range receipts {
					rows = append(rows, []string{r.Target, r.Status, r.Version, r.Message})
				}
				tableTo(cmd.OutOrStdout(), "DESTINATION\tSTATUS\tVERSION\tDETAIL", rows)
			}
			for _, r := range receipts {
				if r.Status != "Saved" {
					return errors.New("one or more destinations did not confirm a saved version")
				}
			}
			return nil
		}}
	publish.Flags().StringVar(&req.Subscription, "azure-subscription", "", "Azure subscription UUID containing the vault")
	publish.Flags().StringVar(&req.Vault, "azure-vault", "", "public Azure Key Vault name")
	publish.Flags().StringVar(&req.Project, "gcp-project", "", "Google Cloud project ID or number")
	publish.Flags().StringVar(&req.AWSAccount, "aws-account", "", "12-digit AWS account ID the AWS CLI is signed in to")
	publish.Flags().StringVar(&req.AWSRegion, "aws-region", "", "AWS region of the Secrets Manager secret")
	publish.Flags().StringVar(&fromFile, "from-file", "", "read the exact UTF-8 bytes from this file")
	secrets.AddCommand(publish)
	cmd.AddCommand(inventory, secrets, cloudDNSCmd(), cloudConnectCmd())
	cmd.AddCommand(infraCmds()...)
	return cmd
}

func decodeDefinition(r io.Reader, d *cloudadmin.Definition) error {
	b, err := io.ReadAll(io.LimitReader(r, maxDefinitionBytes+1))
	if err != nil || len(b) > maxDefinitionBytes {
		return errors.New("could not read a definition of up to 8 MiB")
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err = dec.Decode(d); err != nil || dec.Decode(new(any)) != io.EOF {
		return errors.New("expected a Differently cloud definition in JSON")
	}
	_, err = d.Compare(cloudadmin.Inventory{})
	return err
}

func cloudBody(w http.ResponseWriter, r *http.Request) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		http.Error(w, "expected application/json", http.StatusUnsupportedMediaType)
		return false
	}
	return true
}

func localCloudRoutes(mux *http.ServeMux) {
	m := cloudadmin.New()
	mux.HandleFunc("GET /local/cloud/inventory", func(w http.ResponseWriter, r *http.Request) {
		i := m.Scan(r.Context())
		writeLocalJSON(w, map[string]any{"inventory": i, "definition": i.Definition()})
	})
	mux.HandleFunc("POST /local/cloud/compare", func(w http.ResponseWriter, r *http.Request) {
		if !cloudBody(w, r) {
			return
		}
		var d cloudadmin.Definition
		if err := decodeDefinition(r.Body, &d); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		i := m.Scan(r.Context())
		diff, _ := d.Compare(i)
		writeLocalJSON(w, map[string]any{"inventory": i, "definition": i.Definition(), "differences": diff})
	})
	mux.HandleFunc("POST /local/cloud/secrets", func(w http.ResponseWriter, r *http.Request) {
		if !cloudBody(w, r) {
			return
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 6*cloudadmin.MaxSecretBytes+4096))
		dec.DisallowUnknownFields()
		var req cloudadmin.PublishRequest
		if err := dec.Decode(&req); err != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid secret submission", 400)
			return
		}
		receipts, err := m.Publish(r.Context(), req)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		writeLocalJSON(w, receipts)
	})
}
