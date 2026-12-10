package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// OpenWork with its cloud's managed database and cache, in practice: saved,
// the cluster created, the services reviewed and deployed. The managed needs
// are planned, created and read back by the simulated tool and CLIs, and the
// application's Secret gets their practice connections. Nothing real runs.
func TestPracticeManagedDatabaseAndCache(t *testing.T) {
	for _, tc := range []struct{ cloud, account, location, product string }{
		{"gcp", practiceProject, "us-central1", "Cloud SQL"},
		{"azure", practiceSubscription, "eastus", "Azure Database for MySQL"},
		{"aws", practiceAWSAccount, "us-east-1", "Amazon RDS"},
	} {
		t.Run(tc.cloud, func(t *testing.T) {
			r := startPractice(t)
			project, installation := r.project("Acme support")
			r.ok("POST", "/local/practice/sign-in", map[string]any{"cloud": tc.cloud}, nil)
			file := r.save(map[string]any{"projectId": project, "installation": installation, "name": "acme-" + tc.cloud, "preset": "openwork", "destination": tc.cloud,
				"computers": false, "chartDir": "", "address": "", "context": "", "account": tc.account, "location": tc.location,
				"adminEmail": "me@example.com", "database": "managed", "cache": "managed"})
			r.applyInfrastructure(file, tc.cloud)

			var plan struct {
				ID       string
				Refusals []struct{ Problem, Fix string }
			}
			text := r.ok("POST", "/local/stacks/plan", map[string]string{"stack": "openwork"}, &plan)
			if plan.ID == "" || len(plan.Refusals) > 0 {
				t.Fatalf("the services plan: %s", text)
			}
			if !strings.Contains(text, tc.product) {
				t.Errorf("the services plan does not name %s: %s", tc.product, text)
			}
			r.ok("POST", "/local/stacks/apply", map[string]any{"stack": "openwork", "plan": plan.ID, "understood": true}, nil)
			run := r.waitRun("openwork")
			if !strings.Contains(run, `"done"`) && !strings.Contains(run, `"succeeded"`) && !strings.Contains(run, `"ready"`) {
				t.Fatalf("the deployment: %s", run)
			}
			for i := 0; i < 20; i++ {
				_ = r.p.wait(context.Background(), 2*time.Second)
			}
			if s := r.status(file); s.Deployment != "deployed" || s.Ready != s.Desired || s.Desired == 0 {
				t.Fatalf("after deploying: %+v (%s)", s, run)
			}
			// The application reaches the simulated database and cache.
			r.p.mu.Lock()
			var values []string
			for _, s := range r.p.secrets {
				for _, v := range s.data {
					values = append(values, v)
				}
			}
			r.p.mu.Unlock()
			joined := strings.Join(values, "\n")
			if !strings.Contains(joined, "openwork-database.practice.internal") || !strings.Contains(joined, "practice-database-password") {
				t.Errorf("the application's Secret has no connection to the simulated database")
			}
			if !strings.Contains(joined, "openwork-cache.practice.internal") || !strings.Contains(joined, "practice-cache-password") {
				t.Errorf("the application's Secret has no connection to the simulated cache")
			}
			// A second plan finds them created: nothing left to change.
			if strings.Contains(r.ok("POST", "/local/stacks/plan", map[string]string{"stack": "openwork"}, nil), "needs.database: create") {
				t.Error("after the apply the plan still creates the database")
			}
			if b, err := os.ReadFile(r.p.stateFile()); err != nil || bytes.Contains(b, []byte("practice-database-password")) {
				t.Errorf("the practice state file holds a password, or cannot be read: %v", err)
			}
			r.noRealTool()
		})
	}
}

func (r *practiceRig) applyInfrastructure(file, target string) {
	r.t.Helper()
	r.ok("POST", "/local/practice/apply", map[string]string{"file": file, "target": target}, nil)
	var job practiceJob
	deadline := time.Now().Add(60 * time.Second)
	for {
		r.ok("GET", "/local/practice/apply", nil, &job)
		if job.Status != "running" {
			break
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("the apply is still running:\n%s", strings.Join(job.Steps, "\n"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if job.Status != "ready" {
		r.t.Fatalf("the apply ended %s: %s\n%s", job.Status, job.Error, strings.Join(job.Steps, "\n"))
	}
}

func (r *practiceRig) waitRun(stack string) string {
	r.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		run := r.ok("GET", "/local/stacks/run?stack="+stack, nil, nil)
		if !strings.Contains(run, `"running"`) {
			return run
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("the deployment is still running: %s", run)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
