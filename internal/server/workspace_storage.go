//go:build !js

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/different-ai/differently/internal/workspace"
)

func (s *Server) configureWorkspaces(ctx context.Context) error {
	cfg := s.Config.Workspaces
	if cfg == nil || s.Workspaces != nil {
		return nil
	}
	prefix := cfg.Prefix + "/" + s.Installation
	var objects workspace.Objects
	var err error
	switch cfg.Driver {
	case "azure":
		objects, err = workspace.NewAzure(cfg.Endpoint, cfg.Bucket, prefix, cfg.AzureIdentity)
	case "gcs":
		objects, err = workspace.NewGCS(ctx, cfg.Bucket, prefix, cfg.Signer)
	default:
		objects, err = s.workspaceS3(prefix)
	}
	if err != nil {
		return err
	}
	s.Workspaces = &workspace.Repository{Objects: objects}
	return nil
}

func (s *Server) workspaceS3(prefix string) (workspace.Objects, error) {
	cfg := s.Config.Workspaces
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
	region := cfg.Region
	if region == "" {
		region = "us-east-1"
	}
	return workspace.NewS3(cfg.Endpoint, region, cfg.Bucket, prefix, cred.AccessKey, cred.SecretKey), nil
}
