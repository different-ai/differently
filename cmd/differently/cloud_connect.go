package main

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/different-ai/differently/internal/manifest"
)

// cloudConnectCmd connects kubectl to one target's cluster, under the
// context diff and apply look for, and does nothing when the target has no
// cluster: what a CI job runs before diff or apply, with the cloud's CLI
// already signed in.
func cloudConnectCmd() *cobra.Command {
	var file, target string
	cmd := &cobra.Command{
		Use:   "connect",
		Short: "Connect kubectl to a target's cluster, when it has one",
		Long: `Connects kubectl to the target's cluster under the context differently diff
and apply use: aws eks update-kubeconfig, gcloud container clusters
get-credentials or az aks get-credentials, with the cloud CLI's current
sign-in. A target with no cluster, whose stacks run on its container
service, is left as it is. A cluster that cannot be read counts as one, and
connecting to it fails with the cloud's words.

A CI job runs it after signing in (docs/stacks/ci.md).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if file == "" {
				file = infraDefaultSource()
			}
			if !manifest.IsManifest(file) {
				return fmt.Errorf("%s is not differently.yaml version %d", file, manifest.Version)
			}
			f, _, err := loadInfra(file, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			t, err := bootstrapTarget(f, target)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			host, problem := infraTargetHost(cmd.Context(), t)
			if problem != "" {
				return fmt.Errorf("target %s: %s", t.Name, problem)
			}
			_, missing, problem := readInfraCluster(cmd.Context(), host, f.Cluster.Name, t)
			switch {
			case problem != "":
				return fmt.Errorf("target %s: %s", t.Name, problem)
			case missing:
				fmt.Fprintf(out, "Target %s has no cluster %s: its stacks run on its container service, and kubectl is not needed.\n", t.Name, f.Cluster.Name)
				return nil
			}
			kube := f.infraContext(t)
			connect := infraConnectCommand(host, f, t, kube)
			if _, err := runInstallCommand(cmd.Context(), nil, connect[0], connect[1:]...); err != nil {
				return errors.Join(fmt.Errorf("target %s: could not connect kubectl to cluster %s", t.Name, f.Cluster.Name), err)
			}
			fmt.Fprintf(out, "kubectl reaches the cluster %s of target %s as context %s.\n", f.Cluster.Name, t.Name, kube)
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "differently.yaml version 2, or the folder holding it (default: the one here)")
	cmd.Flags().StringVar(&target, "target", "", "the target (default: the only one)")
	return cmd
}
