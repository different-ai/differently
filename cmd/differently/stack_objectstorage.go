package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/different-ai/differently/internal/chart"
	"github.com/different-ai/differently/internal/needs"
)

// A stack's managed bucket. The recipe creates the bucket and grants it to
// an identity whose access key is the application's S3 credential: an IAM
// user that reaches only it on AWS, the stack identity's service account on
// Google Cloud, whose one HMAC key serves all the stack's buckets. The key
// is made here, when a person applies the stack, and kept in the stack's
// Kubernetes Secret and nowhere else: not in Terraform's state, not in the
// cache, not in the cloud's secret store. The cloud shows a secret once, so
// a key the Secret no longer holds is replaced by a new one. The new key is
// made first, written into the Secret, and the identity's other keys are
// deleted only once the services run with it: a failed step leaves the
// stack the key it had.
//
// The updater in the cluster makes no key. On Google Cloud it does not list
// them either, which takes a permission on the whole project: it asks the
// bucket whether the key in the Secret signs, and stops, for a person to
// run `differently apply`, when the key is missing or refused.

// bucket is a managed bucket's connection without its key, which bucketKeys
// fills in.
func (n *stackNeeds) bucket(role string, c needs.Connection) chart.Connection {
	if n.keyUsers == nil {
		n.keyUsers = map[string]string{}
	}
	n.keyUsers[role] = c.AccessKeyUser
	return chart.Connection{Endpoint: c.Endpoint, Bucket: c.Bucket, Region: c.Region}
}

// bucketProblems says why a managed bucket's key would have nowhere to be
// kept: the description must give both halves to Secret keys.
func bucketProblems(dep *chart.Deployment) []string {
	var problems []string
	for _, n := range dep.Needs {
		if n.Type != chart.ObjectStorage || n.How != chart.Managed {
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
	for _, roles := range n.keysExtra {
		lines = append(lines, fmt.Sprintf("needs.%s: its user has other active access keys than the one in the Secret; apply deletes them", strings.Join(roles, ", ")))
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

// heldKey is a bucket's access key as the Secret holds it, and where.
type heldKey struct{ id, secret, in string }

func (h heldKey) whole() bool { return h.id != "" && h.secret != "" }

// keptKey is the key apply keeps for an identity, and the buckets it serves.
type keptKey struct {
	id    string
	roles []string
}

// bucketKeys gives each managed bucket in connections its access key. read
// returns the bytes currently held in the named Secret. Buckets whose
// identity is the same share its one key. With mint off nothing is changed:
// a bucket whose key the Secret does not hold yet is taken out of
// connections, as not known, and so is one whose key the cloud no longer
// accepts (keysGone). With mint on, a key the Secret lacks, or one the
// cloud no longer accepts, is made anew; the caller writes it into the
// Secret in the same run, and calls retireKeys once the services run with
// it.
func (n *stackNeeds) bucketKeys(ctx context.Context, dep *chart.Deployment, read func(bucketKeySlot) []byte, connections map[string]chart.Connection, mint bool, say func(string, ...any)) error {
	if n == nil {
		return nil
	}
	byUser := map[string][]string{}
	for _, role := range sortedKeysOf(n.keyUsers) {
		if _, ok := connections[role]; ok {
			byUser[n.keyUsers[role]] = append(byUser[n.keyUsers[role]], role)
		}
	}
	for _, user := range sortedKeysOf(byUser) {
		roles := byUser[user]
		held := map[string]heldKey{}
		for _, role := range roles {
			idSlot, secretSlot := keptKeyNames(dep, role)
			held[role] = heldKey{id: string(read(idSlot)), secret: string(read(secretSlot)), in: secretSlot.secret}
		}
		if !mint {
			// Not made yet: diff lists the Secret keys as missing.
			for _, role := range roles {
				if !held[role].whole() {
					delete(connections, role)
				}
			}
		}
		valid, err := n.validKeys(ctx, user, roles, held, connections)
		if err != nil {
			return err
		}
		if !mint {
			extra := false
			for _, role := range roles {
				h, ok := held[role]
				switch {
				case !ok || !h.whole():
				case !valid[h.id]:
					n.keysGone = append(n.keysGone, role)
					delete(connections, role)
				default:
					c := connections[role]
					c.AccessKey, c.SecretKey = h.id, h.secret
					connections[role] = c
					extra = extra || othersActive(valid, h.id)
				}
			}
			if extra && !n.engine.InCluster {
				n.keysExtra = append(n.keysExtra, roles)
			}
			continue
		}
		var keep heldKey
		for _, role := range roles {
			if h := held[role]; h.whole() && valid[h.id] {
				keep = h
				break
			}
		}
		made := false
		if !keep.whole() {
			if n.listsNoKeys() {
				return n.keyMissing(roles[0], held[roles[0]])
			}
			say("Making the access key of %s; it is kept in Secret %s only", strings.Join(roles, ", "), held[roles[0]].in)
			id, secret, err := n.engine.NewAccessKey(ctx, n.req, user)
			if err != nil {
				return fmt.Errorf("needs.%s: making its access key: %w", roles[0], err)
			}
			keep = heldKey{id: id, secret: secret}
			made = true
		}
		// The identity's other keys go after the services run with this
		// one; the updater in the cluster deletes none.
		if !n.engine.InCluster && (made || othersActive(valid, keep.id)) {
			if n.retire == nil {
				n.retire = map[string]keptKey{}
			}
			n.retire[user] = keptKey{id: keep.id, roles: roles}
		}
		for _, role := range roles {
			c := connections[role]
			c.AccessKey, c.SecretKey = keep.id, keep.secret
			connections[role] = c
		}
	}
	return nil
}

// othersActive says the identity has an active key besides id: valid holds
// every active key when a person lists them.
func othersActive(valid map[string]bool, id string) bool {
	for other := range valid {
		if other != id {
			return true
		}
	}
	return false
}

// retireKeys deletes the keys each managed bucket's identity has besides
// the one apply wrote into the stack's Secret. Apply calls it once the
// services run with that key, so nothing still running loses the key it
// reads. A key whose deletion failed is still the identity's, and the next
// `differently apply` deletes it if it is still active.
func (n *stackNeeds) retireKeys(ctx context.Context, say func(string, ...any)) error {
	if n == nil {
		return nil
	}
	for _, user := range sortedKeysOf(n.retire) {
		kept := n.retire[user]
		gone, err := n.engine.RetireAccessKeys(ctx, n.req, user, kept.id)
		if len(gone) > 0 {
			say("Deleted the old access keys of %s: %s", strings.Join(kept.roles, ", "), strings.Join(gone, ", "))
		}
		if err != nil {
			return fmt.Errorf("needs.%s: the services run with the access key in the Secret, and deleting its user's other keys failed: %w. The next `differently apply` deletes those still active", kept.roles[0], err)
		}
	}
	return nil
}

// listsNoKeys says the keys are checked by signing with them, not listed:
// the updater in the cluster on Google Cloud has no right to list HMAC keys.
func (n *stackNeeds) listsNoKeys() bool {
	return n.engine.InCluster && n.req.Target.Cloud == "gcp"
}

// validKeys says which of the keys the Secret holds the cloud accepts. A
// person lists the identity's keys; the updater on Google Cloud signs a
// request to the bucket with each instead, and an answer that is neither
// yes nor no stops it.
func (n *stackNeeds) validKeys(ctx context.Context, user string, roles []string, held map[string]heldKey, connections map[string]chart.Connection) (map[string]bool, error) {
	valid := map[string]bool{}
	if !anyWhole(held) {
		// Nothing to check: there is no key yet.
		return valid, nil
	}
	if !n.listsNoKeys() {
		active, err := n.engine.AccessKeys(ctx, n.req, user)
		if err != nil {
			return nil, fmt.Errorf("needs.%s: reading its access keys: %w", roles[0], err)
		}
		for _, id := range active {
			valid[id] = true
		}
		return valid, nil
	}
	for _, role := range roles {
		h := held[role]
		c, ok := connections[role]
		if !h.whole() || !ok || valid[h.id] {
			continue
		}
		err := n.engine.CheckAccessKey(ctx, needs.Connection{Bucket: c.Bucket, Region: c.Region, Endpoint: c.Endpoint}, h.id, h.secret)
		switch {
		case err == nil:
			valid[h.id] = true
		case errors.Is(err, needs.ErrKeyRejected):
		default:
			return nil, fmt.Errorf("needs.%s: checking the HMAC key in Secret %s: %w", role, h.in, err)
		}
	}
	return valid, nil
}

func anyWhole(held map[string]heldKey) bool {
	for _, h := range held {
		if h.whole() {
			return true
		}
	}
	return false
}

// keyMissing is why the updater in the cluster stops at a bucket whose key
// is missing or refused: it makes none and widens nothing, and a person's
// `differently apply` makes a new one.
func (n *stackNeeds) keyMissing(role string, h heldKey) error {
	if !h.whole() {
		return fmt.Errorf("needs.%s: the HMAC key of the stack identity is not in Secret %s, and the updater in the cluster makes none. Run `differently apply` to make one", role, h.in)
	}
	return fmt.Errorf("needs.%s: Cloud Storage refuses the HMAC key in Secret %s, and the updater in the cluster makes no new one. Run `differently apply` to replace it", role, h.in)
}
