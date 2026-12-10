//go:build !js

package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/different-ai/differently/internal/config"
	allocation "github.com/different-ai/differently/internal/storage"

	"github.com/different-ai/differently/internal/workspace"
)

func (s *Server) configureWorkspaces(ctx context.Context) error {
	cfg := s.Config.Workspaces
	if cfg == nil || s.Workspaces != nil {
		return nil
	}
	objects, err := s.workspaceObjects(ctx, *cfg)
	if err != nil {
		return err
	}
	s.Workspaces = &workspace.Repository{Objects: objects}
	return nil
}

func (s *Server) workspaceObjects(ctx context.Context, cfg config.WorkspaceConfig) (workspace.Objects, error) {
	prefix := cfg.Prefix + "/" + s.Installation
	switch cfg.Driver {
	case "azure":
		return workspace.NewAzure(cfg.Endpoint, cfg.Bucket, prefix, cfg.AzureIdentity)
	case "gcs":
		return workspace.NewGCS(ctx, cfg.Bucket, prefix, cfg.Signer)
	default:
		return s.workspaceS3(ctx, cfg, prefix)
	}
}

func (s *Server) workspaceS3(ctx context.Context, cfg config.WorkspaceConfig, prefix string) (workspace.Objects, error) {
	region := cfg.Region
	if region == "" {
		region = "us-east-1"
	}
	if cfg.AWSIdentity == "default" {
		return workspace.NewAWSS3(ctx, cfg.Endpoint, region, cfg.Bucket, prefix)
	}
	if strings.HasPrefix(cfg.CredentialRef, "secret:") && s.Secrets == nil {
		return nil, fmt.Errorf("workspace storage requires the secrets sealing key")
	}
	value, err := CredentialResolver(s.Store, s.Secrets)(cfg.CredentialRef)
	var cred struct {
		AccessKey string
		SecretKey string
	}
	if err != nil || json.Unmarshal([]byte(value), &cred) != nil || cred.AccessKey == "" || cred.SecretKey == "" {
		return nil, fmt.Errorf("cannot load workspace storage credential as JSON with accessKey and secretKey")
	}
	return workspace.NewS3(cfg.Endpoint, region, cfg.Bucket, prefix, cred.AccessKey, cred.SecretKey), nil
}

func (s *Server) configureStorage(ctx context.Context) error {
	cfg := s.Config.Storage
	if cfg == nil || s.Storage != nil {
		return nil
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	var catalog workspace.Objects
	var pools []allocation.Pool
	found := make(map[string]bool)
	for _, p := range cfg.Pools {
		store := p.Store
		endpoint, _ := url.Parse(store.Endpoint)
		identity := p.Public().Provider + "\n" + strings.ToLower(endpoint.Scheme) + "://" + strings.ToLower(endpoint.Host) + "\n" + store.Bucket + "\n" + store.Prefix
		sum := sha256.Sum256([]byte(identity + "\n" + strings.ToLower(store.Region)))
		fingerprint := hex.EncodeToString(sum[:])
		if found[identity] {
			return fmt.Errorf("storage pool %s shares an object namespace with another pool", p.Name)
		}
		found[identity] = true
		objects, err := s.workspaceObjects(ctx, store)
		if err != nil {
			return fmt.Errorf("configure storage pool %s: %w", p.Name, err)
		}
		if cfg.Catalog == p.Name {
			catalog = objects
		}
		pools = append(pools, allocation.Pool{StoragePool: p.Public(), Fingerprint: fingerprint, Objects: objects})
	}
	s.Storage = allocation.New(catalog, pools, cfg.DefaultBytes)
	s.Storage.CheckDestination = s.storageDestinationAllowed
	if s.Config.Workspaces == nil && s.Workspaces == nil {
		// The same catalog holds workspace orchestration records. The bound
		// allocation holds the files and versions in its own home.
		s.Workspaces = &workspace.Repository{Objects: catalog}
	}
	return nil
}
