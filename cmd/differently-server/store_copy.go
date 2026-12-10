package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"github.com/different-ai/differently/internal/config"
	"github.com/different-ai/differently/internal/store"
)

func copyConfiguredStores(ctx context.Context, from, to string) (int, error) {
	srcCfg, err := loadConfig(from, false, "")
	if err != nil {
		return 0, err
	}
	dstCfg, err := loadConfig(to, false, "")
	if err != nil {
		return 0, err
	}
	for _, cfg := range []config.Config{srcCfg, dstCfg} {
		driver, ok := store.Lookup(cfg.Store.Driver)
		if !ok || !driver.Durable {
			return 0, fmt.Errorf("store-copy requires a durable driver, got %q", cfg.Store.Driver)
		}
	}
	src, err := openStore(ctx, srcCfg)
	if err != nil {
		return 0, err
	}
	defer src.Close()
	source, ok := src.(store.TransferStore)
	if !ok {
		return 0, errors.New("source driver does not support copying")
	}
	rows, err := source.Export(ctx)
	if err != nil {
		return 0, err
	}
	records, err := store.CheckTransfer(rows)
	if err != nil {
		return 0, err
	}
	if dstCfg.Store.Driver == "file" {
		if err := publishFileCopy(ctx, dstCfg, records); err != nil {
			return 0, err
		}
	} else if err := writeStoreCopy(ctx, dstCfg, records); err != nil {
		return 0, err
	}
	return len(records), nil
}

func writeStoreCopy(ctx context.Context, cfg config.Config, records []store.Change) (err error) {
	dst, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, dst.Close()) }()
	target, ok := dst.(store.TransferStore)
	if !ok {
		return errors.New("destination driver does not support copying")
	}
	if migrator, ok := dst.(store.Migrator); ok {
		if err := migrator.Migrate(ctx); err != nil {
			return err
		}
	}
	if err := target.Import(ctx, records); err != nil {
		return err
	}
	rows, err := target.Export(ctx)
	if err != nil {
		return err
	}
	copied, err := store.CheckTransfer(rows)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(records, copied) {
		return errors.New("destination differs from source")
	}
	return nil
}

// Publish both the file journal and audit chain together, after a cold read.
func publishFileCopy(ctx context.Context, cfg config.Config, records []store.Change) error {
	final := filepath.Join(cfg.DataDir, "store")
	if _, err := os.Lstat(final); err == nil {
		return errors.New("destination store directory already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(cfg.DataDir, 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(cfg.DataDir, ".store-copy-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	parent, err := os.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer parent.Close()
	cfg.DataDir = stage
	if err := writeStoreCopy(ctx, cfg, records); err != nil {
		return err
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	copied, err := st.(store.TransferStore).Export(ctx)
	err = errors.Join(err, st.Close())
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(records, copied) {
		return errors.New("reopened file store differs from source")
	}
	if err := os.Rename(filepath.Join(stage, "store"), final); err != nil {
		return err
	}
	return parent.Sync()
}
