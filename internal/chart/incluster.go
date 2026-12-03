package chart

import (
	"fmt"
	"strings"
)

// The images of the containers Differently runs itself when a stack asks
// for a need as a container and the chart has none of its own.
const (
	mysqlImage = "mysql:8.4"
	redisImage = "redis:7-alpine"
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
	// applied without being shown. Nil when there is no password.
	Secret     map[string]any
	Connection Connection
}

// CanRunInCluster reports whether Differently has a container for the type.
func CanRunInCluster(needType string) bool { return needType == "mysql" || needType == "redis" }

// RunInCluster builds the container for one need. password is used for a
// database and ignored for a cache; the caller makes it once and keeps it.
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

	switch needType {
	case "mysql":
		// MySQL names take letters, digits and underscores.
		db := strings.ReplaceAll(stack, "-", "_")
		out := InCluster{Name: name, Workload: "statefulset/" + name}
		out.Secret = map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": meta(), "type": "Opaque",
			"stringData": map[string]any{"password": password}}
		fromSecret := map[string]any{"secretKeyRef": map[string]any{"name": name, "key": "password"}}
		container := map[string]any{
			"name": "mysql", "image": mysqlImage,
			"ports": []any{map[string]any{"name": "mysql", "containerPort": 3306}},
			"env": []any{
				map[string]any{"name": "MYSQL_DATABASE", "value": db},
				map[string]any{"name": "MYSQL_USER", "value": db},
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
			URL:  fmt.Sprintf("mysql://%s:%s@%s:3306/%s", db, password, host, db),
			Host: host, Port: 3306, Database: db, Username: db, Password: password,
		}
		return out, nil
	case "redis":
		container := map[string]any{
			"name": "redis", "image": redisImage,
			"ports":          []any{map[string]any{"name": "redis", "containerPort": 6379}},
			"readinessProbe": map[string]any{"exec": map[string]any{"command": []any{"redis-cli", "ping"}}, "periodSeconds": 5},
		}
		return InCluster{
			Name: name, Workload: "deployment/" + name,
			Objects: []map[string]any{
				service(6379),
				{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": meta(), "spec": map[string]any{
					"replicas": 1, "selector": selector, "template": pod(container),
				}},
			},
			Connection: Connection{URL: fmt.Sprintf("redis://%s:6379", host), Host: host, Port: 6379},
		}, nil
	}
	return InCluster{}, fmt.Errorf("Differently has no container for %s; give existing, or use a chart that runs its own", needType)
}

// NewPassword makes a password safe inside a connection URL.
func NewPassword() (string, error) { return random(24) }
