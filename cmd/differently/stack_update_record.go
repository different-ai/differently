package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/platform"
)

// updateRecord is where a stack's update record is kept, where the stack
// runs: a ConfigMap in its namespace on a cluster, and an object beside the
// stack's state in the target's state bucket on a container service, read
// and written with the cloud's CLI as whoever runs apply or update.
type updateRecord struct {
	stack string
	// kube and namespace are the cluster's, on a cluster.
	kube, namespace string
	// objects is the target's state bucket, on a container service.
	objects *stateObjects
}

// updateRecordKey is the record's object in the target's state bucket.
func updateRecordKey(stack string) string { return "stacks/" + stack + "/updates.json" }

func updateRecordAt(m *manifest.Manifest, at stackPlace) (updateRecord, error) {
	if at.Platform == "" || at.Platform == platform.Cluster {
		return updateRecord{stack: at.Stack, kube: at.Kube, namespace: at.Namespace}, nil
	}
	f, err := infraFromManifest(m)
	if err != nil {
		return updateRecord{}, err
	}
	i := slices.IndexFunc(f.Targets, func(t infraTarget) bool { return t.Name == at.Target })
	if i < 0 {
		return updateRecord{}, fmt.Errorf("target %s is not one of the file's targets", at.Target)
	}
	return updateRecord{stack: at.Stack, objects: &stateObjects{installation: m.Installation, t: f.Targets[i]}}, nil
}

// name is the record as a person finds it.
func (r updateRecord) name() string {
	if r.objects != nil {
		return r.objects.address(updateRecordKey(r.stack))
	}
	return updateStoreName(r.stack)
}

// read reads the record, nil when there is none.
func (r updateRecord) read(ctx context.Context) (*updateStore, error) {
	if r.objects == nil {
		return readUpdateStore(ctx, r.kube, r.namespace, r.stack)
	}
	data, ok, err := r.objects.read(ctx, updateRecordKey(r.stack))
	if err != nil || !ok {
		return nil, err
	}
	st := &updateStore{}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, fmt.Errorf("%s holds a record that is not JSON: %w", r.name(), err)
	}
	return st, nil
}

func (r updateRecord) write(ctx context.Context, st *updateStore) error {
	if r.objects == nil {
		return writeUpdateStore(ctx, r.kube, r.namespace, r.stack, st)
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return r.objects.write(ctx, updateRecordKey(r.stack), b)
}

// seed spreads a release's rollout over the installations that take it:
// the namespace's UID on a cluster, and on a container service the state
// bucket, whose name holds the installation, the target and its account.
func (r updateRecord) seed(ctx context.Context) (string, error) {
	if r.objects != nil {
		return r.objects.bucket() + "/" + r.stack, nil
	}
	uid, err := toolRun(ctx, "kubectl", "--context", r.kube, "get", "namespace", r.namespace, "-o", "jsonpath={.metadata.uid}")
	if err != nil {
		return "", fmt.Errorf("kubectl could not read the namespace %s: %w", r.namespace, err)
	}
	return strings.TrimSpace(uid) + "/" + r.stack, nil
}
