package main

import (
	"context"
	"fmt"
	"slices"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/needs"
)

// A stack's managed bucket. Reached with identity, it is granted to the
// application's own service account and has no key at all. Reached with
// keys, the recipe creates the bucket and an identity that reaches only it
// (an IAM user on AWS, a service account on Google Cloud); its access key
// is made here, when the stack is applied, and kept in the stack's
// Kubernetes Secret and nowhere else: not in Terraform's state, not in the
// cache, not in the cloud's secret store. The cloud shows a secret once, so
// a key the Secret no longer holds is replaced by a new one.

// bucket is a managed bucket's connection without its key, which bucketKeys
// fills in for one reached with keys.
func (n *stackNeeds) bucket(role string, c needs.Connection) chart.Connection {
	if c.AccessKeyUser != "" {
		if n.keyUsers == nil {
			n.keyUsers = map[string]string{}
		}
		n.keyUsers[role] = c.AccessKeyUser
	}
	return chart.Connection{API: c.API, Endpoint: c.Endpoint, Bucket: c.Bucket, Region: c.Region}
}

// bucketProblems says why a managed bucket's key would have nowhere to be
// kept: the description must give both halves to Secret keys.
func bucketProblems(dep *chart.Deployment) []string {
	var problems []string
	for _, n := range dep.Needs {
		if n.Type != chart.ObjectStorage || n.How != chart.Managed || n.Access != chart.AccessKeys {
			continue
		}
		if id, secret := keptKeyNames(dep, n.Name); id.key == "" || secret.key == "" {
			problems = append(problems, fmt.Sprintf("needs.%s: a managed bucket's access key is kept in the stack's Secret, and the chart's description gives no Secret key its accessKey and its secretKey. Map both to Secret keys, or give existing:", n.Name))
		}
	}
	return problems
}

// keyLines are the lines `diff` shows for a managed bucket whose key the
// Secret holds and the cloud no longer has.
func (n *stackNeeds) keyLines() []string {
	if n == nil {
		return nil
	}
	var lines []string
	for _, role := range n.keysGone {
		lines = append(lines, fmt.Sprintf("needs.%s: the access key in the Secret is no longer one its user has; apply makes a new one and the services restart to read it", role))
	}
	return lines
}

type bucketKeySlot struct {
	secret, key string
}

// keptKeyNames locates the chart's credentials in its main or named Secrets.
func keptKeyNames(dep *chart.Deployment, need string) (id, secret bucketKeySlot) {
	for _, object := range dep.AllSecrets() {
		for _, k := range object.Keys {
			if k.From != chart.FromNeed || k.Need != need {
				continue
			}
			switch k.Field {
			case "accessKey":
				id = bucketKeySlot{object.Name, k.Key}
			case "secretKey":
				secret = bucketKeySlot{object.Name, k.Key}
			}
		}
	}
	return id, secret
}

// bucketKeys gives each managed bucket in connections its access key. read
// returns the bytes currently held in the named Secret. With mint off nothing is changed: a
// bucket whose key the Secret does not hold yet is taken out of
// connections, as not known. With mint on, a key the Secret lacks, or one
// the user no longer has, is made anew; the caller writes it into the
// Secret in the same run.
func (n *stackNeeds) bucketKeys(ctx context.Context, dep *chart.Deployment, read func(bucketKeySlot) []byte, connections map[string]chart.Connection, mint bool, say func(string, ...any)) error {
	if n == nil {
		return nil
	}
	for _, role := range sortedKeysOf(n.keyUsers) {
		c, ok := connections[role]
		if !ok {
			continue
		}
		idKey, secretKey := keptKeyNames(dep, role)
		id, secret := string(read(idKey)), string(read(secretKey))
		if !mint && (id == "" || secret == "") {
			// Not made yet: diff lists the Secret keys as missing.
			delete(connections, role)
			continue
		}
		active, err := n.engine.AccessKeys(ctx, n.req, n.keyUsers[role])
		if err != nil {
			return fmt.Errorf("needs.%s: reading its access keys: %w", role, err)
		}
		if !mint {
			if !slices.Contains(active, id) {
				n.keysGone = append(n.keysGone, role)
				delete(connections, role)
				continue
			}
		} else {
			if id == "" || secret == "" || !slices.Contains(active, id) {
				say("Making the access key of %s; it is kept in Secret %s only", role, secretKey.secret)
				if id, secret, err = n.engine.NewAccessKey(ctx, n.req, n.keyUsers[role]); err != nil {
					return fmt.Errorf("needs.%s: making its access key: %w", role, err)
				}
			}
		}
		c.AccessKey, c.SecretKey = id, secret
		connections[role] = c
	}
	return nil
}
