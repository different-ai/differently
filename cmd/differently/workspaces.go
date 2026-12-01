package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/id"
	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/api"
	"github.com/spf13/cobra"
)

func workspacePath(wid string) string { return "/v1/workspaces/" + url.PathEscape(wid) }

func workspaceProject(path string) string {
	if project := load().Project; project != "" {
		return path + "?projectId=" + url.QueryEscape(project)
	}
	return path
}

func workspaceCmd() *cobra.Command {
	group := &cobra.Command{Use: "workspace", Short: "Seed, save and move a portable directory"}
	var opts api.WorkspaceCreateRequest
	var seed, metadataFile string
	requirements := new(api.WorkspaceRequirements)
	placement := new(api.Placement)
	create := &cobra.Command{Use: "create", Args: cobra.NoArgs, Short: "Create a detached workspace with a pinned seed version", RunE: func(cmd *cobra.Command, _ []string) error {
		opts.ProjectID = load().Project
		var err error
		if opts.Metadata, err = readMetadata(metadataFile); err != nil {
			return err
		}
		if seed != "" {
			name, version, ok := strings.Cut(seed, "@")
			if !ok {
				return fmt.Errorf("--seed takes NAME@VERSION")
			}
			opts.Seed = &api.WorkspaceSeedRef{Name: name, Version: version}
		}
		if len(placement.AllowedEgress) > 0 || len(placement.AllowedPools) > 0 {
			requirements.Placement = placement
		}
		if len(requirements.Capabilities) > 0 || len(requirements.PreferredCapabilities) > 0 || requirements.Placement != nil {
			opts.Requirements = requirements
		}
		var ws api.Workspace
		if err := cli().Do(ctx(), http.MethodPost, "/v1/workspaces", opts, &ws); err != nil {
			return err
		}
		return writeJSON(cmd.OutOrStdout(), ws)
	}}
	create.Flags().StringSliceVar(&requirements.Capabilities, "capability", nil, "required sandbox capabilities")
	create.Flags().StringSliceVar(&requirements.PreferredCapabilities, "prefer", nil, "preferred sandbox capabilities")
	create.Flags().StringSliceVar(&placement.AllowedEgress, "allow-egress", nil, "allowed effective egress modes: none, allowlist, public")
	create.Flags().StringSliceVar(&placement.AllowedPools, "allow-pool", nil, "restrict all sandboxes for this workspace to these pools")
	create.Flags().StringVar(&opts.StorageID, "storage", "", "existing storage allocation ID")
	create.Flags().StringVar(&opts.Template, "template", "", "configured sandbox template")
	create.Flags().StringVar(&opts.Directory, "directory", "", "absolute directory for workspace files")
	create.Flags().StringVar(&opts.Classification, "classification", "", "placement classification")
	create.Flags().StringVar(&seed, "seed", "", "immutable seed NAME@VERSION")
	create.Flags().StringVar(&metadataFile, "metadata", "", "JSON object file for stable workspace metadata")
	create.Flags().IntVar(&opts.CheckpointIntervalSeconds, "checkpoint-interval", 0, "periodic checkpoint interval in seconds")
	group.AddCommand(create,
		&cobra.Command{Use: "detach-storage ID", Args: cobra.ExactArgs(1), Short: "Detach storage after the workspace sandbox has ended", RunE: func(_ *cobra.Command, args []string) error {
			return raw(http.MethodDelete, workspaceProject(workspacePath(args[0])+"/storage"), nil)
		}},
		&cobra.Command{Use: "seed NAME VERSION DIRECTORY", Args: cobra.ExactArgs(3), Short: "Publish an immutable starter directory", RunE: publishWorkspaceSeed},
		&cobra.Command{Use: "get ID", Args: cobra.ExactArgs(1), Short: "Show workspace, writer generation and last committed checkpoint", RunE: func(_ *cobra.Command, args []string) error {
			return raw(http.MethodGet, workspaceProject(workspacePath(args[0])), nil)
		}},
		&cobra.Command{Use: "manifest ID", Args: cobra.ExactArgs(1), Short: "Show the committed file tree", RunE: func(_ *cobra.Command, args []string) error {
			return raw(http.MethodGet, workspaceProject(workspacePath(args[0])+"/checkpoint"), nil)
		}},
		&cobra.Command{Use: "usage ID", Args: cobra.ExactArgs(1), Short: "Show metadata, retained bytes and verified transfer activity", RunE: func(_ *cobra.Command, args []string) error {
			return raw(http.MethodGet, workspaceProject(workspacePath(args[0])+"/usage"), nil)
		}},
		&cobra.Command{Use: "list", Args: cobra.NoArgs, Short: "List workspaces in the current project", RunE: func(_ *cobra.Command, _ []string) error {
			return raw(http.MethodGet, workspaceProject("/v1/workspaces"), nil)
		}},
		&cobra.Command{Use: "operation ID OPERATION", Args: cobra.ExactArgs(2), Short: "Show a durable workspace operation", RunE: func(_ *cobra.Command, args []string) error {
			return raw(http.MethodGet, workspaceProject(workspacePath(args[0])+"/operations/"+url.PathEscape(args[1])), nil)
		}},
		&cobra.Command{Use: "wait ID OPERATION", Args: cobra.ExactArgs(2), Short: "Wait for a workspace operation to finish", RunE: waitWorkspace},
	)
	for _, kind := range []string{"open", "attach", "checkpoint", "move", "recover"} {
		var pool, requestID, sandboxMetadataFile, readCopy string
		var quiesced, initializeEmpty bool
		run := &cobra.Command{Use: kind + " ID", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			key := requestID
			if key == "" {
				key = id.New("cli")
			}
			var op api.WorkspaceOperation
			path := workspaceProject(workspacePath(args[0]) + "/" + kind)
			metadata, err := readMetadata(sandboxMetadataFile)
			if err != nil {
				return err
			}
			req := api.WorkspaceOperationRequest{Pool: pool, ReadCopy: readCopy, InitializeEmpty: initializeEmpty, Quiesced: quiesced, SandboxMetadata: metadata}
			if err := cli().Do(ctx(), http.MethodPost, path, req, &op, http.Header{"Idempotency-Key": {key}}); err != nil {
				return err
			}
			return writeJSON(cmd.OutOrStdout(), op)
		}}
		if kind != "checkpoint" {
			run.Flags().StringVar(&pool, "pool", "", "destination pool")
			run.Flags().StringVar(&readCopy, "read-copy", "", "restore from this verified storage copy")
			run.Flags().StringVar(&sandboxMetadataFile, "sandbox-metadata", "", "JSON object file for the new sandbox record")
		}
		if kind == "open" {
			run.Short = "Reuse, wake or recover a workspace automatically"
			run.Flags().BoolVar(&initializeEmpty, "initialize-empty", false, "allow first open of a new workspace without a seed")
		}
		if kind == "move" {
			run.Flags().BoolVar(&quiesced, "quiesced", false, "confirm that application writers have stopped")
		}
		run.Flags().StringVar(&requestID, "request-id", "", "stable idempotency key for retries")
		group.AddCommand(run)
	}
	return group
}

func readMetadata(filename string) (api.Metadata, error) {
	if filename == "" {
		return nil, nil
	}
	file, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, api.MaxMetadataBytes+1))
	var metadata api.Metadata
	if err != nil || len(raw) > api.MaxMetadataBytes || json.Unmarshal(raw, &metadata) != nil || metadata == nil {
		return nil, fmt.Errorf("metadata must be a JSON object of at most %d bytes", api.MaxMetadataBytes)
	}
	return metadata, metadata.Validate()
}

func waitWorkspace(cmd *cobra.Command, args []string) error {
	cl, c := cli(), ctx()
	path := workspaceProject(workspacePath(args[0]) + "/operations/" + url.PathEscape(args[1]))
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		var op api.WorkspaceOperation
		if err := cl.Do(c, http.MethodGet, path, nil, &op); err != nil {
			return err
		}
		if op.Status == "succeeded" || op.Status == "failed" {
			if err := writeJSON(cmd.OutOrStdout(), op); err != nil {
				return err
			}
			if op.Status == "failed" {
				return fmt.Errorf("workspace %s failed", op.Kind)
			}
			return nil
		}
		select {
		case <-c.Done():
			return c.Err()
		case <-ticker.C:
		}
	}
}

func publishWorkspaceSeed(cmd *cobra.Command, args []string) error {
	root, err := os.OpenRoot(args[2])
	if err != nil {
		return err
	}
	defer root.Close()
	data := map[string][]byte{}
	manifest := api.WorkspaceManifest{Version: 1}
	var total int64
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > workspace.MaxFileSize || total+info.Size() > workspace.MaxTotalSize || len(manifest.Files) == workspace.MaxFiles {
			return fmt.Errorf("seed has an unsupported file type or exceeds workspace limits")
		}
		file, err := root.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		raw, err := io.ReadAll(io.LimitReader(file, workspace.MaxFileSize+1))
		fresh, statErr := file.Stat()
		if err != nil || statErr != nil || !os.SameFile(info, fresh) || len(raw) != int(info.Size()) ||
			fresh.ModTime() != info.ModTime() || fresh.Mode() != info.Mode() {
			return fmt.Errorf("seed file changed during capture")
		}
		sum := workspace.SHA(raw)
		manifest.Files = append(manifest.Files, api.WorkspaceFile{Path: path, Size: int64(len(raw)), Mode: uint32(info.Mode().Perm()), SHA256: sum})
		data[sum] = raw
		total += info.Size()
		return nil
	})
	if err != nil {
		return err
	}
	manifest, err = workspace.Normalize(manifest)
	if err != nil {
		return err
	}
	cl, c := cli(), ctx()
	req := api.WorkspaceSeedRequest{WorkspaceSeedRef: api.WorkspaceSeedRef{Name: args[0], Version: args[1]}, ProjectID: load().Project, Manifest: manifest}
	var upload api.WorkspaceSeedUpload
	if err := cl.Do(c, http.MethodPost, "/v1/workspace-seeds", req, &upload); err != nil {
		return err
	}
	httpClient := &http.Client{Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for sum, grant := range upload.Uploads {
		raw, ok := data[sum]
		if !ok {
			return fmt.Errorf("unexpected seed upload grant")
		}
		request, err := http.NewRequestWithContext(c, http.MethodPut, grant.URL, bytes.NewReader(raw))
		if err != nil {
			return fmt.Errorf("invalid signed upload URL")
		}
		for key, value := range grant.Headers {
			request.Header.Set(key, value)
		}
		out, err := httpClient.Do(request)
		if err != nil {
			return fmt.Errorf("seed upload could not reach object storage")
		}
		out.Body.Close()
		if out.StatusCode/100 != 2 && out.StatusCode != 409 && out.StatusCode != 412 {
			return fmt.Errorf("seed upload failed with HTTP %d", out.StatusCode)
		}
	}
	path := workspaceProject("/v1/workspace-seeds/" + url.PathEscape(args[0]) + "/" + url.PathEscape(args[1]) + "/complete")
	var seed api.WorkspaceSeed
	if err := cl.Do(c, http.MethodPost, path, map[string]any{}, &seed); err != nil {
		return err
	}
	return writeJSON(cmd.OutOrStdout(), seed)
}
