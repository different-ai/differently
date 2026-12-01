package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/different-ai/differently/internal/id"
	"github.com/different-ai/differently/internal/workspace"
	"github.com/different-ai/differently/pkg/api"
	"github.com/spf13/cobra"
)

const allocationEndpoint = "/v1/storage/allocations"

func storagePath(args ...string) string {
	path := allocationEndpoint
	for _, arg := range args {
		path += "/" + url.PathEscape(arg)
	}
	return path
}

func storageProjectQuery(path string, more url.Values) string {
	if more == nil {
		more = url.Values{}
	}
	if p := load().Project; p != "" {
		more.Set("projectId", p)
	}
	if len(more) > 0 {
		path += "?" + more.Encode()
	}
	return path
}

func storageRequest(cmd *cobra.Command, method, path string, in any, requestID string) error {
	var out json.RawMessage
	var headers []http.Header
	if requestID != "" {
		headers = append(headers, http.Header{"Idempotency-Key": {requestID}})
	}
	if err := cli().Do(ctx(), method, path, in, &out, headers...); err != nil {
		return err
	}
	return writeJSON(cmd.OutOrStdout(), out)
}

func decodeStorageFile(file string, target any) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 4<<20))
	dec.DisallowUnknownFields()
	return dec.Decode(target)
}

func storageCmd() *cobra.Command {
	group := &cobra.Command{Use: "storage", Short: "Allocate and operate storage independently of sandboxes"}
	group.AddCommand(
		&cobra.Command{Use: "pools", Short: "List registered storage pools", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			return storageRequest(cmd, http.MethodGet, "/v1/storage/pools", nil, "")
		}},
		&cobra.Command{Use: "verify POOL", Short: "Verify the running identity and object operations", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			return storageRequest(cmd, http.MethodPost, "/v1/storage/pools/"+url.PathEscape(args[0])+"/verify", nil, "")
		}},
		&cobra.Command{Use: "preview REQUEST.json", Short: "Explain storage and optional compute placement", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
			var req api.StoragePlacementRequest
			if err := decodeStorageFile(args[0], &req); err != nil {
				return err
			}
			if req.ProjectID == "" {
				req.ProjectID = load().Project
			}
			return storageRequest(cmd, http.MethodPost, "/v1/storage/preview", req, "")
		}},
		&cobra.Command{Use: "update ID REQUEST.json", Short: "Renew expiry, change byte limits or update metadata", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
			var req api.StorageUpdateRequest
			if err := decodeStorageFile(args[1], &req); err != nil {
				return err
			}
			return storageRequest(cmd, http.MethodPatch, storageProjectQuery(storagePath(args[0]), nil), req, "")
		}},
		&cobra.Command{Use: "usage", Short: "Show observed project storage and transfer usage", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
			return storageRequest(cmd, http.MethodGet, storageProjectQuery("/v1/storage/usage", nil), nil, "")
		}},
		&cobra.Command{Use: "locality WORKSPACE COMPUTE-POOL", Short: "Preview keeping, moving or copying an attached allocation", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
			req := api.PreviewSandboxRequest{WorkspaceID: args[0], CreateSandboxRequest: api.CreateSandboxRequest{
				ProjectID: load().Project, Placement: &api.Placement{AllowedPools: []string{args[1]}},
			}}
			return storageRequest(cmd, http.MethodPost, "/v1/sandboxes/preview", req, "")
		}},
	)
	var requestID string
	create := &cobra.Command{Use: "create REQUEST.json", Short: "Create an isolated storage allocation", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		var req api.StorageCreateRequest
		if err := decodeStorageFile(args[0], &req); err != nil {
			return err
		}
		if req.ProjectID == "" {
			req.ProjectID = load().Project
		}
		return storageRequest(cmd, http.MethodPost, allocationEndpoint, req, storageCLIKey(requestID))
	}}
	create.Flags().StringVar(&requestID, "request-id", "", "stable idempotency key for retries")
	group.AddCommand(create)
	var pool, state, cursor string
	list := &cobra.Command{Use: "list", Short: "List allocations in a project", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		q := url.Values{"pool": {pool}, "status": {state}, "cursor": {cursor}}
		return storageRequest(cmd, http.MethodGet, storageProjectQuery(allocationEndpoint, q), nil, "")
	}}
	list.Flags().StringVar(&pool, "pool", "", "filter by storage pool")
	list.Flags().StringVar(&state, "status", "", "filter by allocation status")
	list.Flags().StringVar(&cursor, "cursor", "", "continue after this allocation")
	group.AddCommand(list)
	for _, action := range []struct{ use, short, method, prefix string }{
		{"get ID", "Inspect an allocation and its copies", http.MethodGet, ""},
		{"release ID", "Release an allocation according to its retention policy", http.MethodDelete, ""},
		{"versions ID", "List committed and pending versions", http.MethodGet, "versions"},
		{"files ID VERSION", "Show a committed file manifest", http.MethodGet, "versions"},
		{"abort ID VERSION", "Abandon a pending upload", http.MethodDelete, "versions"},
		{"operation ID OPERATION", "Inspect copy progress or an actionable error", http.MethodGet, "operations"},
		{"cancel ID OPERATION", "Cancel an unfinished migration or replica", http.MethodDelete, "operations"},
		{"delete-copy ID COPY", "Delete a read-only or retired copy", http.MethodDelete, "copies"},
	} {
		count := strings.Count(action.use, " ")
		group.AddCommand(&cobra.Command{Use: action.use, Short: action.short, Args: cobra.ExactArgs(count), RunE: func(cmd *cobra.Command, args []string) error {
			parts := []string{args[0]}
			if action.prefix != "" {
				parts = append(parts, action.prefix)
			}
			parts = append(parts, args[1:]...)
			return storageRequest(cmd, action.method, storageProjectQuery(storagePath(parts...), nil), nil, "")
		}})
	}
	group.AddCommand(&cobra.Command{Use: "purge ID", Short: "Release and explicitly remove the allocation's retained files and copies", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		return storageRequest(cmd, http.MethodDelete, storageProjectQuery(storagePath(args[0]), url.Values{"purge": {"true"}}), nil, "")
	}})
	group.AddCommand(storageVersionCmd(), storageCopyCmd("migrate"), storageCopyCmd("replica"))
	return group
}

func storageVersionCmd() *cobra.Command {
	group := &cobra.Command{Use: "version", Short: "Reserve, upload and commit an immutable file tree"}
	var reqKey, baseVersion string
	begin := &cobra.Command{Use: "begin ID MANIFEST.json", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		req := api.StorageVersionRequest{BaseVersion: baseVersion}
		if err := decodeStorageFile(args[1], &req.Manifest); err != nil {
			return err
		}
		return storageRequest(cmd, http.MethodPost, storageProjectQuery(storagePath(args[0], "versions"), nil), req, storageCLIKey(reqKey))
	}}
	begin.Flags().StringVar(&baseVersion, "base", "", "current committed version, or empty for first version")
	begin.Flags().StringVar(&reqKey, "request-id", "", "stable idempotency key")
	group.AddCommand(begin, &cobra.Command{Use: "upload ID VERSION INDEX FILE", Args: cobra.ExactArgs(4), RunE: func(cmd *cobra.Command, args []string) error {
		index, err := strconv.Atoi(args[2])
		if err != nil || index < 0 {
			return fmt.Errorf("file index must be nonnegative")
		}
		file, err := os.Open(args[3])
		if err != nil {
			return err
		}
		defer file.Close()
		raw, err := io.ReadAll(io.LimitReader(file, workspace.MaxFileSize+1))
		if err != nil {
			return err
		}
		if len(raw) > workspace.MaxFileSize {
			return fmt.Errorf("file exceeds the manifest file size limit")
		}
		path := storagePath(args[0], "versions", args[1], "files", args[2])
		return storageRequest(cmd, http.MethodPut, storageProjectQuery(path, nil), raw, "")
	}}, &cobra.Command{Use: "commit ID VERSION", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		return storageRequest(cmd, http.MethodPost, storageProjectQuery(storagePath(args[0], "versions", args[1], "commit"), nil), nil, "commit-"+args[1])
	}})
	var copyID string
	download := &cobra.Command{Use: "download ID VERSION INDEX", Short: "Download a verified file to stdout", Args: cobra.ExactArgs(3), RunE: func(cmd *cobra.Command, args []string) error {
		index, err := strconv.Atoi(args[2])
		if err != nil || index < 0 {
			return fmt.Errorf("file index must be nonnegative")
		}
		data, err := cli().DownloadStorageFile(ctx(), load().Project, args[0], args[1], index, copyID)
		if err != nil {
			return err
		}
		_, err = cmd.OutOrStdout().Write(data)
		return err
	}}
	download.Flags().StringVar(&copyID, "copy", "", "read a version from a verified read-only copy")
	group.AddCommand(download)
	return group
}

func storageCopyCmd(kind string) *cobra.Command {
	var requestID, retention string
	var fallback bool
	cmd := &cobra.Command{Use: kind + " ID POOL", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		var body any = api.StorageMigrationRequest{Pool: args[1], SourceRetention: retention}
		action := "migrations"
		if kind == "replica" {
			action, body = "replicas", api.StorageReplicaRequest{Pool: args[1], FallbackHome: fallback}
		}
		return storageRequest(cmd, http.MethodPost, storageProjectQuery(storagePath(args[0], action), nil), body, storageCLIKey(requestID))
	}}
	cmd.Flags().StringVar(&requestID, "request-id", "", "stable idempotency key for retries")
	if kind == "migrate" {
		cmd.Short = "Move the writable home after verifying every retained version"
		cmd.Flags().StringVar(&retention, "source-retention", api.StorageRetain, "keep (retain) or remove (purge) the previous copy")
	} else {
		cmd.Short = "Create or refresh a verified read-only copy"
		cmd.Flags().BoolVar(&fallback, "fallback-home", false, "read the requested version from the home if the copy cannot serve it")
	}
	return cmd
}

func storageCLIKey(key string) string {
	if key == "" {
		return id.New("cli")
	}
	return key
}
