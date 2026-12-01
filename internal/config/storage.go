package config

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/different-ai/differently/pkg/api"
)

type StorageConfig struct {
	Catalog      string              `json:"catalog"`
	DefaultBytes int64               `json:"defaultBytes,omitempty"`
	Pools        []StoragePoolConfig `json:"pools"`
}

type StoragePoolConfig struct {
	Name          string          `json:"name"`
	Residency     []string        `json:"residency,omitempty"`
	ComputeRegion string          `json:"computeRegion,omitempty"`
	Ownership     string          `json:"ownership,omitempty"`
	Disabled      bool            `json:"disabled,omitempty"`
	Store         WorkspaceConfig `json:"store"`
}

var storageName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

func (c StorageConfig) Validate() error {
	if len(c.Pools) == 0 || len(c.Pools) > 32 || c.DefaultBytes < 0 || c.DefaultBytes > 1<<50 {
		return fmt.Errorf("storage needs 1 to 32 pools and a default byte limit between zero and 1 PiB")
	}
	names := make(map[string]bool)
	for _, p := range c.Pools {
		if !storageName.MatchString(p.Name) || names[p.Name] || p.Store.Region == "" {
			return fmt.Errorf("storage pool %q needs a unique lowercase name and region", p.Name)
		}
		if p.Ownership != "" && p.Ownership != "imported" && p.Ownership != "managed" {
			return fmt.Errorf("storage pool %q ownership must be imported or managed", p.Name)
		}
		if err := p.Store.Validate(); err != nil {
			return fmt.Errorf("storage pool %q: %w", p.Name, err)
		}
		names[p.Name] = true
	}
	if !names[c.Catalog] {
		return fmt.Errorf("storage.catalog must name a configured pool")
	}
	return nil
}

func (p StoragePoolConfig) Public() api.StoragePool {
	driver := p.Store.Driver
	if driver == "" {
		driver = "s3"
	}
	ownership := p.Ownership
	if ownership == "" {
		ownership = "imported"
	}
	return api.StoragePool{
		Name: p.Name, Provider: driver, Region: strings.ToLower(p.Store.Region), Residency: p.Residency,
		Ownership: ownership, Enabled: !p.Disabled, ComputeRegion: p.ComputeRegion,
	}
}
