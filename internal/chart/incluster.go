package chart

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// The images of the containers Differently runs itself when a stack asks
// for a need as a container and the chart has none of its own.
const (
	mysqlImage = "mysql:8.4"
	redisImage = "redis:7-alpine"
	// Versity Gateway, Apache-2.0: one process that serves the S3 API over a
	// folder, with one access key. Pinned by version and by the digest of its
	// multi-architecture manifest.
	objectStorageImage = "versity/versitygw:v1.11.0@sha256:8319a530d08d537426e2f855bae5280709795dc73a3f0c347973ef915d6343c5"
	objectStoragePort  = 7070
)

// InCluster is a need run as a container beside the application: the
// Kubernetes objects to apply, the workload to wait for, and the connection
// to hand the chart. It is for trying an application out: one pod, one
// volume, no backups.
type InCluster struct {
	// Name is the name of every object: <stack>-<need>.
	Name string
	// Workload is what to wait for, as kubectl names it.
	Workload string
	Objects  []map[string]any
	// Secret is the object that holds the password, kept apart so it is
	// applied without being shown.
	Secret     map[string]any
	Connection Connection
}

// CanRunInCluster reports whether Differently has a container for the type.
func CanRunInCluster(needType string) bool {
	return needType == "mysql" || needType == "redis" || needType == ObjectStorage
}

// ContainerHoldsData reports whether the type's container keeps data on a
// volume: it needs a disk from the cluster's default StorageClass.
func ContainerHoldsData(needType string) bool {
	return needType == "mysql" || needType == ObjectStorage
}

// RunInCluster builds the container for one need. The caller makes the
// password once and keeps it.
func RunInCluster(stack, need, needType, namespace, password string) (InCluster, error) {
	name := stack + "-" + need
	labels := map[string]any{
		"app.kubernetes.io/name":       needType,
		"app.kubernetes.io/instance":   name,
		"app.kubernetes.io/managed-by": "differently",
		"differently.dev/stack":        stack,
	}
	meta := func() map[string]any {
		return map[string]any{"name": name, "namespace": namespace, "labels": labels}
	}
	host := fmt.Sprintf("%s.%s.svc.cluster.local", name, namespace)
	service := func(port int) map[string]any {
		return map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": meta(), "spec": map[string]any{
			"selector": map[string]any{"app.kubernetes.io/instance": name},
			"ports":    []any{map[string]any{"name": needType, "port": port, "targetPort": port}},
		}}
	}
	pod := func(container map[string]any, volumes ...any) map[string]any {
		spec := map[string]any{"containers": []any{container}}
		if len(volumes) > 0 {
			spec["volumes"] = volumes
		}
		return map[string]any{"metadata": map[string]any{"labels": labels}, "spec": spec}
	}
	selector := map[string]any{"matchLabels": map[string]any{"app.kubernetes.io/instance": name}}
	// Only the stack's own namespace reaches it: not a sandbox, and not
	// another application in the cluster. A cluster whose network does not
	// enforce NetworkPolicy ignores this, and the password still stands.
	onlyTheNamespace := func(port int) map[string]any {
		return map[string]any{"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": meta(), "spec": map[string]any{
			"podSelector": selector,
			"policyTypes": []any{"Ingress"},
			"ingress": []any{map[string]any{
				"from":  []any{map[string]any{"podSelector": map[string]any{}}},
				"ports": []any{map[string]any{"protocol": "TCP", "port": port}},
			}},
		}}
	}
	secret := map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": meta(), "type": "Opaque",
		"stringData": map[string]any{"password": password}}
	fromSecret := map[string]any{"secretKeyRef": map[string]any{"name": name, "key": "password"}}

	switch needType {
	case "mysql":
		// MySQL names take letters, digits and underscores, and a user's
		// name at most 32 characters.
		db := strings.ReplaceAll(stack, "-", "_")
		user := mysqlUser(db)
		out := InCluster{Name: name, Workload: "statefulset/" + name, Secret: secret}
		container := map[string]any{
			"name": "mysql", "image": mysqlImage,
			"ports": []any{map[string]any{"name": "mysql", "containerPort": 3306}},
			"env": []any{
				map[string]any{"name": "MYSQL_DATABASE", "value": db},
				map[string]any{"name": "MYSQL_USER", "value": user},
				map[string]any{"name": "MYSQL_PASSWORD", "valueFrom": fromSecret},
				map[string]any{"name": "MYSQL_ROOT_PASSWORD", "valueFrom": fromSecret},
			},
			"readinessProbe": map[string]any{
				"exec":          map[string]any{"command": []any{"sh", "-c", `mysqladmin ping -h 127.0.0.1 -u root -p"$MYSQL_ROOT_PASSWORD"`}},
				"periodSeconds": 5, "failureThreshold": 30,
			},
			// A new cloud disk holds lost+found, and mysqld refuses to
			// initialise a folder that is not empty: mount a folder of it.
			"volumeMounts": []any{map[string]any{"name": "data", "mountPath": "/var/lib/mysql", "subPath": "mysql"}},
		}
		out.Objects = []map[string]any{
			onlyTheNamespace(3306),
			service(3306),
			{"apiVersion": "apps/v1", "kind": "StatefulSet", "metadata": meta(), "spec": map[string]any{
				"serviceName": name, "replicas": 1, "selector": selector, "template": pod(container),
				"volumeClaimTemplates": []any{map[string]any{
					"metadata": map[string]any{"name": "data"},
					"spec": map[string]any{"accessModes": []any{"ReadWriteOnce"},
						"resources": map[string]any{"requests": map[string]any{"storage": "10Gi"}}},
				}},
			}},
		}
		out.Connection = Connection{
			URL:  fmt.Sprintf("mysql://%s:%s@%s:3306/%s", user, password, host, db),
			Host: host, Port: 3306, Database: db, Username: user, Password: password,
		}
		return out, nil
	case "redis":
		// REDISCLI_AUTH is what redis-cli reads, so the probe signs in.
		container := map[string]any{
			"name": "redis", "image": redisImage,
			"args":  []any{"redis-server", "--requirepass", "$(REDIS_PASSWORD)"},
			"ports": []any{map[string]any{"name": "redis", "containerPort": 6379}},
			"env": []any{
				map[string]any{"name": "REDIS_PASSWORD", "valueFrom": fromSecret},
				map[string]any{"name": "REDISCLI_AUTH", "valueFrom": fromSecret},
			},
			"readinessProbe": map[string]any{"exec": map[string]any{"command": []any{"redis-cli", "ping"}}, "periodSeconds": 5},
		}
		return InCluster{
			Name: name, Workload: "deployment/" + name, Secret: secret,
			Objects: []map[string]any{
				onlyTheNamespace(6379),
				service(6379),
				{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": meta(), "spec": map[string]any{
					"replicas": 1, "selector": selector, "template": pod(container),
				}},
			},
			Connection: Connection{URL: fmt.Sprintf("redis://:%s@%s:6379", password, host), Host: host, Port: 6379, Password: password},
		}, nil
	case ObjectStorage:
		// The gateway serves each folder of its data folder as a bucket, to
		// the one access key it is started with and to nobody else: a request
		// that is not signed with it is refused. The access key's name is the
		// container's, and its secret half is the Secret's password. The
		// bucket is the folder an init container makes; both mount a folder of
		// the disk, so the disk's own lost+found is not served as a bucket.
		mounts := []any{map[string]any{"name": "data", "mountPath": "/data", "subPath": "buckets"}}
		container := map[string]any{
			"name": "object-storage", "image": objectStorageImage,
			"args":  []any{"--health", "/health", "posix", "/data"},
			"ports": []any{map[string]any{"name": "s3", "containerPort": objectStoragePort}},
			"env": []any{
				map[string]any{"name": "ROOT_ACCESS_KEY", "value": name},
				map[string]any{"name": "ROOT_SECRET_KEY", "valueFrom": fromSecret},
			},
			"readinessProbe": map[string]any{
				"httpGet":       map[string]any{"path": "/health", "port": objectStoragePort},
				"periodSeconds": 5, "failureThreshold": 30,
			},
			"volumeMounts": mounts,
		}
		template := pod(container)
		template["spec"].(map[string]any)["initContainers"] = []any{map[string]any{
			"name": "bucket", "image": objectStorageImage,
			"command":      []any{"mkdir", "-p", "/data/" + name},
			"volumeMounts": mounts,
		}}
		return InCluster{
			Name: name, Workload: "statefulset/" + name, Secret: secret,
			Objects: []map[string]any{
				onlyTheNamespace(objectStoragePort),
				service(objectStoragePort),
				{"apiVersion": "apps/v1", "kind": "StatefulSet", "metadata": meta(), "spec": map[string]any{
					"serviceName": name, "replicas": 1, "selector": selector, "template": template,
					"volumeClaimTemplates": []any{map[string]any{
						"metadata": map[string]any{"name": "data"},
						"spec": map[string]any{"accessModes": []any{"ReadWriteOnce"},
							"resources": map[string]any{"requests": map[string]any{"storage": "10Gi"}}},
					}},
				}},
			},
			Connection: Connection{
				API: APIS3, Endpoint: fmt.Sprintf("http://%s:%d", host, objectStoragePort), Bucket: name, Region: DefaultRegion, PathStyle: true,
				AccessKey: name, SecretKey: password,
			},
		}, nil
	}
	return InCluster{}, fmt.Errorf("Differently has no container for %s; give existing, or use a chart that runs its own", needType)
}

// mysqlUser is the database's user: the database's name, shortened to the
// 32 characters MySQL allows with a few of its hash so two long names that
// start alike stay apart.
func mysqlUser(db string) string {
	if len(db) <= 32 {
		return db
	}
	sum := sha256.Sum256([]byte(db))
	return db[:23] + "_" + hex.EncodeToString(sum[:4])
}

// NewPassword makes a password safe inside a connection URL.
func NewPassword() (string, error) { return random(24) }
