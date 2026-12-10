package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/different-ai/differently/internal/manifest"
	"github.com/different-ai/differently/internal/needs"
	"github.com/different-ai/differently/internal/platform"
	"github.com/different-ai/differently/internal/platform/ecs"
	"github.com/different-ai/differently/internal/tfrun"
)

// fakeECS is an AWS account as the ECS platform sees it: the AWS CLI and
// the tool that applies its configurations. events is everything that
// changed something, in order.
type fakeECS struct {
	t  *testing.T
	mu sync.Mutex
	// denySecret makes Secrets Manager refuse every secret's value, as it
	// does an identity that may read everything else; denyPassword only
	// the database's password, which RDS keeps in a secret of its own.
	denySecret, denyPassword bool
	// secretFails is the error Secrets Manager answers a read with.
	secretFails string

	events []string
	ran    []string
	// unlocked counts the plans made without the state lock, locked the
	// others (tfrun.NoStateLock).
	unlocked, locked int
	objects          map[string]string // s3 key → body
	secrets          map[string]string // secret name → value
	// atWait is the stack's secret as the services were last waited for.
	atWait string
	// secretFiles are the modes of the files secrets were written from.
	secretFiles []os.FileMode
	cluster     string // status of the target's cluster, "" for none
	created     bool
	certificate string // status every certificate has
	migration   string // the migration's exit code
	rollout     string // the services' rolloutState
	rules       [][2]string
	ruleTags    map[string][2]string // rule → installation, stack

	// The tool's side: each configuration's main.tf, serving and revision.
	main     map[string]string
	planned  map[string][]string // the names of the files each configuration was last planned with
	serving  map[string]map[string]string
	revision int
	applies  map[string]int

	// The needs' side: the stack identity's configuration, and whether it
	// was applied. With managed, the needs also make a database, and the
	// security group it lets in.
	needsMain    string
	needsApplied bool
	managed      bool
	// recorded is the network `differently cloud apply` recorded for the
	// target, as its output; "" for none.
	recorded string
	// With bucket, the needs make a bucket, whose user's access keys are
	// keys; made counts the keys made.
	bucket bool
	keys   []string
	made   int
	// route53 answers the DNS commands of a dns entry, when set.
	route53 *fakeRoute53
}

// ecsRecorded is the network cloud apply recorded: the one the file names.
const ecsRecorded = `{"vpc_id":"vpc-0123456789abcdef0","private_subnets":["subnet-0aaaaaaaaaaaaaaa1","subnet-0bbbbbbbbbbbbbbb2"],"public_subnets":["subnet-0ccccccccccccccc3","subnet-0ddddddddddddddd4"]}`

// ecsClients is the security group the fake needs make for the stack.
const ecsClients = "sg-0clients0000001"

// ecsBalancer is the stack's own load balancer, as its configuration's
// output gives it.
const ecsBalancer = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/app/acme-prod-notes/50dc6c495c0c9189"

func newFakeECS(t *testing.T) *fakeECS {
	f := &fakeECS{t: t, objects: map[string]string{}, secrets: map[string]string{}, certificate: "ISSUED", migration: "0", rollout: "COMPLETED",
		main: map[string]string{}, planned: map[string][]string{}, serving: map[string]map[string]string{}, applies: map[string]int{}, recorded: ecsRecorded}
	oldRun, oldTF, oldHelm, oldNet, oldLook, oldRunner := toolRun, ecsTerraform, ecsHelmTemplate, ecsNetwork, toolLook, toolRunner
	oldInfra, oldFetch := infraTerraformRunner, fetchCertificate
	toolRunner = ecsNeedsRunner{f: f, next: oldRunner}
	infraTerraformRunner = ecsTargetRunner{ecsNeedsRunner{f: f, next: oldRunner}}
	fetchCertificate = func(context.Context, string) (string, error) { return "-----BEGIN CERTIFICATE-----", nil }
	toolLook = func(name string) (string, error) {
		if name == "aws" {
			return "/fake/aws", nil
		}
		return oldLook(name)
	}
	toolRun = func(ctx context.Context, name string, args ...string) (string, error) {
		if name != "aws" {
			return oldRun(ctx, name, args...)
		}
		return f.aws(args)
	}
	ecsTerraform = f
	t.Cleanup(func() {
		toolRun, ecsTerraform, ecsHelmTemplate, ecsNetwork, toolLook, toolRunner = oldRun, oldTF, oldHelm, oldNet, oldLook, oldRunner
		infraTerraformRunner, fetchCertificate = oldInfra, oldFetch
	})
	return f
}

// ecsNeedsRunner is the AWS CLI and OpenTofu as the needs run them, in the
// same fake account: on ECS they make the stack identity even for a stack
// with no managed need. The state bucket is there already, and so is the
// network `differently cloud apply` made for the target.
type ecsNeedsRunner struct {
	f    *fakeECS
	next needs.Runner
}

// ecsTargetRunner is the same tools as `differently cloud apply` runs them,
// to read the target's outputs.
type ecsTargetRunner struct{ r ecsNeedsRunner }

func (t ecsTargetRunner) Run(ctx context.Context, cmd tfrun.Command) ([]byte, []byte, error) {
	return t.r.Run(ctx, needs.Command(cmd))
}

func (t ecsTargetRunner) LookPath(name string) (string, error) { return t.r.LookPath(name) }

func (r ecsNeedsRunner) LookPath(name string) (string, error) {
	switch name {
	case "aws", "tofu":
		return "/fake/" + name, nil
	case "terraform":
		return "", errors.New("not found")
	}
	return r.next.LookPath(name)
}

func (r ecsNeedsRunner) Run(ctx context.Context, cmd needs.Command) ([]byte, []byte, error) {
	f := r.f
	line := cmd.Name + " " + strings.Join(cmd.Args, " ")
	has := func(words string) bool { return strings.Contains(line, words) }
	switch {
	case cmd.Name == "aws" && has("s3api head-bucket"):
		return nil, nil, nil
	case cmd.Name == "aws" && has("iam list-access-keys"):
		f.mu.Lock()
		defer f.mu.Unlock()
		var meta []string
		for _, id := range f.keys {
			meta = append(meta, `{"AccessKeyId":"`+id+`","Status":"Active","CreateDate":"2026-12-01T00:00:00Z"}`)
		}
		return []byte(`{"AccessKeyMetadata":[` + strings.Join(meta, ",") + `]}`), nil, nil
	case cmd.Name == "aws" && has("iam create-access-key"):
		f.mu.Lock()
		defer f.mu.Unlock()
		f.made++
		id := fmt.Sprintf("AKIAMADE%d", f.made)
		f.keys = append(f.keys, id)
		f.event("make access key %s", id)
		return []byte(`{"AccessKey":{"AccessKeyId":"` + id + `","SecretAccessKey":"wJalrMade` + fmt.Sprint(f.made) + `"}}`), nil, nil
	case cmd.Name == "aws" && has("iam delete-access-key"):
		f.mu.Lock()
		defer f.mu.Unlock()
		id := argAfter(cmd.Args, "--access-key-id")
		f.keys = slices.DeleteFunc(f.keys, func(k string) bool { return k == id })
		f.event("delete access key %s", id)
		return nil, nil, nil
	case cmd.Name == "aws" && has("secretsmanager get-secret-value") && has("rds!db"):
		if f.denySecret || f.denyPassword {
			return nil, []byte("\nAn error occurred (AccessDeniedException) when calling the GetSecretValue operation: User: arn:aws:sts::123456789012:assumed-role/differently-ci-1a2b3c4d-diff/GitHubActions is not authorized to perform: secretsmanager:GetSecretValue on resource: rds!db-1 because no identity-based policy allows the secretsmanager:GetSecretValue action\n"), errors.New("exit status 254")
		}
		return []byte(`{"username":"notes","password":"` + fakePassword + `"}` + "\n"), nil, nil
	case cmd.Name == "aws":
		out, err := f.aws(cmd.Args)
		if err != nil {
			return nil, []byte(err.Error()), err
		}
		return []byte(out), nil, nil
	case has("tofu version"):
		return []byte(`{"terraform_version":"1.11.2"}`), nil, nil
	case has("tofu init"):
		return nil, nil, nil
	case has("tofu plan"):
		b, err := os.ReadFile(filepath.Join(cmd.Dir, "main.tf"))
		if err != nil {
			return nil, []byte(err.Error()), err
		}
		f.mu.Lock()
		f.needsMain = string(b)
		f.mu.Unlock()
		return nil, nil, os.WriteFile(strings.TrimPrefix(argWith(cmd.Args, "-out="), "-out="), []byte("plan"), 0o600)
	case has("tofu show -json"):
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.needsApplied {
			return []byte(`{"resource_changes":[]}`), nil, nil
		}
		changes := `{"address":"aws_iam_role.differently_application","mode":"managed","type":"aws_iam_role","name":"differently_application","change":{"actions":["create"],"after":{"name":"acme-prod-notes-app"}}}`
		if f.bucket {
			changes += `,{"address":"aws_s3_bucket.files","mode":"managed","type":"aws_s3_bucket","name":"files","change":{"actions":["create"],"after":{"bucket":"acme-prod-notes-files-123456789012"}}}` +
				`,{"address":"aws_iam_user.files","mode":"managed","type":"aws_iam_user","name":"files","change":{"actions":["create"],"after":{"name":"acme-prod-notes-files"}}}`
		}
		if f.managed {
			changes += `,{"address":"module.database.aws_db_instance.this[0]","mode":"managed","type":"aws_db_instance","name":"this","change":{"actions":["create"],"after":{"identifier":"acme-notes-database"}}}` +
				`,{"address":"aws_security_group.differently_clients","mode":"managed","type":"aws_security_group","name":"differently_clients","change":{"actions":["create"],"after":{"name":"acme-prod-notes-clients"}}}`
		}
		return []byte(`{"resource_changes":[` + changes + `]}`), nil, nil
	case has("tofu apply"):
		f.mu.Lock()
		defer f.mu.Unlock()
		f.event("apply the needs")
		f.needsApplied = true
		return nil, nil, nil
	case has("tofu output") && strings.Contains(cmd.Dir, "differently-target-outputs-"):
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.recorded == "" {
			return []byte("{}"), nil, nil
		}
		return []byte(`{"network":{"value":` + f.recorded + `}}`), nil, nil
	case has("tofu output"):
		f.mu.Lock()
		defer f.mu.Unlock()
		if !f.needsApplied || (!f.managed && !f.bucket) {
			return []byte("{}"), nil, nil
		}
		outputs := []string{`"differently_tool":{"value":"tofu"}`}
		if f.managed {
			outputs = append(outputs, `"database":{"value":{"host":"acme-notes-database.abc.eu-west-1.rds.amazonaws.com",`+
				`"password_secret_arn":"arn:aws:secretsmanager:eu-west-1:123456789012:secret:rds!db-1","database":"notes","username":"notes","region":"eu-west-1"}}`,
				`"stack_clients":{"value":{"security_group_id":"`+ecsClients+`"}}`)
		}
		if f.bucket {
			outputs = append(outputs, `"files":{"value":{"bucket":"acme-prod-notes-files-123456789012","region":"eu-west-1","endpoint":"https://s3.eu-west-1.amazonaws.com","user":"acme-prod-notes-files"}}`)
		}
		return []byte("{" + strings.Join(outputs, ",") + "}"), nil, nil
	case cmd.Name == "tofu" || cmd.Name == "terraform":
		return nil, []byte("the fake ECS account does not run " + line), errors.New("exit status 1")
	}
	return r.next.Run(ctx, cmd)
}

func (f *fakeECS) event(format string, a ...any) {
	f.events = append(f.events, fmt.Sprintf(format, a...))
}

func arg(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func (f *fakeECS) aws(args []string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	command := strings.Join(args, " ")
	if args[0] == "route53" && f.route53 != nil {
		return f.route53.aws(args)
	}
	f.ran = append(f.ran, command)
	if arg(args, "--region") != "eu-west-1" {
		f.t.Errorf("aws %s: not in the target's region", command)
	}
	switch {
	case strings.HasPrefix(command, "sts get-caller-identity"):
		return `{"Account":"123456789012","Arn":"arn:aws:iam::123456789012:user/operator"}`, nil
	case strings.HasPrefix(command, "eks describe-cluster "):
		// The target has no EKS cluster: its stacks run on ECS.
		return "", errors.New("An error occurred (ResourceNotFoundException) when calling the DescribeCluster operation: No cluster found for name: differently.")
	case strings.HasPrefix(command, "s3 cp s3://"):
		key := strings.TrimPrefix(args[2], "s3://")
		body, ok := f.objects[key]
		if !ok {
			return "", errors.New("fatal error: An error occurred (404) when calling the HeadObject operation: Not Found")
		}
		return body, nil
	case strings.HasPrefix(command, "s3 cp "):
		b, err := os.ReadFile(args[2])
		if err != nil {
			return "", err
		}
		f.objects[strings.TrimPrefix(args[3], "s3://")] = string(b)
		f.event("record %s", recordWords(b))
		return "", nil
	case strings.HasPrefix(command, "s3 rm "):
		delete(f.objects, strings.TrimPrefix(args[2], "s3://"))
		f.event("forget the record")
		return "", nil
	case strings.HasPrefix(command, "ec2 describe-subnets"):
		return `[["subnet-0aaaaaaaaaaaaaaa1","eu-west-1a"],["subnet-0bbbbbbbbbbbbbbb2","eu-west-1b"]]`, nil
	case strings.HasPrefix(command, "ecs describe-clusters"):
		if f.cluster == "" {
			return "None", nil
		}
		return f.cluster, nil
	case strings.HasPrefix(command, "ecs create-cluster"):
		f.cluster, f.created = "ACTIVE", true
		f.event("create cluster %s", arg(args, "--cluster-name"))
		return "ACTIVE", nil
	case strings.HasPrefix(command, "acm describe-certificate"):
		return f.certificate, nil
	case strings.HasPrefix(command, "acm wait"):
		if f.certificate != "ISSUED" {
			return "", errors.New("Waiter CertificateValidated failed: Max attempts exceeded")
		}
		return "", nil
	case strings.HasPrefix(command, "secretsmanager get-secret-value"):
		if f.denySecret {
			return "", errors.New("An error occurred (AccessDeniedException) when calling the GetSecretValue operation: User: arn:aws:sts::123456789012:assumed-role/differently-ci-1a2b3c4d-diff/GitHubActions is not authorized to perform: secretsmanager:GetSecretValue on resource: " + arg(args, "--secret-id") + " because no identity-based policy allows the secretsmanager:GetSecretValue action")
		}
		if f.secretFails != "" {
			return "", errors.New(f.secretFails)
		}
		v, ok := f.secrets[arg(args, "--secret-id")]
		if !ok {
			return "", errors.New("An error occurred (ResourceNotFoundException) when calling the GetSecretValue operation: Secrets Manager can't find the specified secret value")
		}
		return v, nil
	case strings.HasPrefix(command, "secretsmanager put-secret-value"):
		path, ok := strings.CutPrefix(arg(args, "--secret-string"), "file://")
		if !ok {
			f.t.Errorf("a secret's value is given on the command line: %s", command)
			return "", errors.New("refused")
		}
		info, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		f.secretFiles = append(f.secretFiles, info.Mode().Perm())
		b, _ := os.ReadFile(path)
		f.secrets[arg(args, "--secret-id")] = string(b)
		f.event("write secret %s", arg(args, "--secret-id"))
		return "v1", nil
	case strings.HasPrefix(command, "ecs run-task"):
		f.event("run migration %s", arg(args, "--task-definition"))
		return "arn:aws:ecs:eu-west-1:123456789012:task/acme-prod/0migration", nil
	case strings.HasPrefix(command, "ecs wait tasks-stopped"):
		return "", nil
	case strings.HasPrefix(command, "ecs describe-tasks"):
		return f.migration, nil
	case strings.HasPrefix(command, "ecs update-service") && strings.Contains(command, "--force-new-deployment"):
		f.event("restart %s", arg(args, "--service"))
		return arg(args, "--service"), nil
	case strings.HasPrefix(command, "ecs wait services-stable"):
		f.event("wait for services")
		f.atWait = f.secrets["differently/acme/prod/notes"]
		return "", nil
	case strings.HasPrefix(command, "ecs describe-services") && strings.Contains(command, "rolloutState"):
		serving := f.serving[ecs.StateKey("notes")]
		if strings.Contains(command, "acme-prod-wiki-") {
			serving = f.serving[ecs.StateKey("wiki")]
		}
		var out []map[string]any
		for _, name := range args[5:] {
			if strings.HasPrefix(name, "--") {
				break
			}
			def := ""
			for k, v := range serving {
				if "acme-prod-"+k == name || strings.HasSuffix(name, k) {
					def = v
				}
			}
			out = append(out, map[string]any{"name": name, "deployments": []map[string]string{{"definition": def, "state": f.rollout}}})
		}
		b, _ := json.Marshal(out)
		return string(b), nil
	case strings.HasPrefix(command, "ecs describe-services"):
		var rows [][]any
		for _, name := range args[5:] {
			if strings.HasPrefix(name, "--") {
				break
			}
			rows = append(rows, []any{name, 1, 1})
		}
		b, _ := json.Marshal(rows)
		return string(b), nil
	case strings.HasPrefix(command, "elbv2 describe-listeners --listener-arns "):
		return "arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/app/web/50dc6c495c0c9188\n", nil
	case strings.HasPrefix(command, "elbv2 describe-load-balancers --load-balancer-arns arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/app/web/50dc6c495c0c9188 "):
		return `["web-1234567890.eu-west-1.elb.amazonaws.com","Z32O12XQLNTSW2"]`, nil
	case strings.HasPrefix(command, "elbv2 describe-rules"):
		b, _ := json.Marshal(f.rules)
		return string(b), nil
	case strings.HasPrefix(command, "elbv2 describe-tags"):
		type tag struct{ Key, Value string }
		var out struct {
			TagDescriptions []struct {
				ResourceArn string
				Tags        []tag
			}
		}
		for _, a := range args[3:] {
			if strings.HasPrefix(a, "--") {
				break
			}
			d := struct {
				ResourceArn string
				Tags        []tag
			}{ResourceArn: a}
			if it, ok := f.ruleTags[a]; ok {
				d.Tags = []tag{{"differently-installation", it[0]}, {"differently-stack", it[1]}}
			}
			out.TagDescriptions = append(out.TagDescriptions, d)
		}
		b, _ := json.Marshal(out)
		return string(b), nil
	}
	f.t.Errorf("the fake AWS CLI has no answer for aws %s", command)
	return "", errors.New("unexpected command")
}

func recordWords(b []byte) string {
	var r ecsRelease
	if json.Unmarshal(b, &r) != nil {
		return "unreadable"
	}
	return r.Status + " " + r.Version
}

var taskDefinitionRE = regexp.MustCompile(`resource "aws_ecs_task_definition" "([^"]+)"`)

func (f *fakeECS) Plan(ctx context.Context, cfg tfrun.Config, files map[string][]byte, create bool) (tfrun.Plan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(files[tfrun.MainFile]) == 0 || len(files[tfrun.BackendFile]) == 0 {
		f.t.Errorf("%s: planned with no main.tf or backend.hcl", cfg.Key)
	}
	f.planned[cfg.Key] = slices.Sorted(maps.Keys(files))
	if no, err := tfrun.NoStateLock(ctx, false, create); err != nil {
		return tfrun.Plan{}, err
	} else if no {
		f.unlocked++
	} else {
		f.locked++
	}
	plan := tfrun.Plan{Tool: tfrun.ToolInfo{Product: "OpenTofu", Version: "1.11.1"}, Changes: []tfrun.ResourceChange{{Address: "x", Action: "create"}}}
	plan.Changes[0].Address = cfg.Key + "\x00" + string(files[tfrun.MainFile]) + "\x00" + string(files[ecsServingFile])
	return plan, nil
}

func (f *fakeECS) Apply(ctx context.Context, cfg tfrun.Config, plan tfrun.Plan) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := strings.SplitN(plan.Changes[0].Address, "\x00", 3)
	// As Terraform does, a task definition gets a new revision only when
	// the configuration changed.
	changed := f.main[cfg.Key] != parts[1]
	f.main[cfg.Key] = parts[1]
	serving := map[string]string{}
	if parts[2] != "" {
		var v struct{ Serving map[string]string }
		if err := json.Unmarshal([]byte(parts[2]), &v); err != nil {
			f.t.Fatal(err)
		}
		serving = v.Serving
	}
	f.serving[cfg.Key] = serving
	f.applies[cfg.Key]++
	if cfg.Key == ecs.StateKey("notes") {
		if changed {
			f.revision++
		}
		f.event("apply services serving %s", servingWords(serving))
	} else {
		f.event("apply %s", strings.TrimPrefix(cfg.Key, "stacks/notes/"))
	}
	return nil
}

func servingWords(serving map[string]string) string {
	if len(serving) == 0 {
		return "nothing"
	}
	var out []string
	for _, k := range sortedKeysOf(serving) {
		out = append(out, k+"@"+serving[k][strings.LastIndex(serving[k], ":")+1:])
	}
	return strings.Join(out, ",")
}

func (f *fakeECS) Outputs(ctx context.Context, cfg tfrun.Config, files map[string][]byte) (map[string]json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	main, applied := f.main[cfg.Key]
	if !applied {
		return nil, nil
	}
	out := map[string]json.RawMessage{}
	// Any of the tests' stacks: most have notes alone, and some a wiki too.
	stack := "notes"
	if strings.Contains(cfg.Key, "/wiki/") {
		stack = "wiki"
	}
	switch cfg.Key {
	case ecs.BaseKey(stack):
		out["security_group"] = json.RawMessage(`"sg-0stack"`)
		certs := map[string]any{}
		for _, h := range regexp.MustCompile(`domain_name\s+= "([^"]+)"`).FindAllStringSubmatch(main, -1) {
			certs[h[1]] = map[string]any{"arn": "arn:aws:acm:eu-west-1:123456789012:certificate/" + h[1],
				"validation": []map[string]string{{"name": "_x." + h[1] + ".", "type": "CNAME", "value": "_y.acm-validations.aws."}}}
		}
		b, _ := json.Marshal(certs)
		out["certificates"] = b
	case ecs.StateKey(stack):
		defs := map[string]string{}
		for _, m := range taskDefinitionRE.FindAllStringSubmatch(main, -1) {
			defs[m[1]] = fmt.Sprintf("arn:aws:ecs:eu-west-1:123456789012:task-definition/%s:%d", m[1], f.revision)
		}
		b, _ := json.Marshal(defs)
		out["task_definitions"] = b
		b, _ = json.Marshal(ecs.Kept{Volume: strings.Contains(main, `resource "aws_efs_file_system"`), Registry: strings.Contains(main, `"aws_secretsmanager_secret" "registry"`)})
		out["kept"] = b
	case ecs.LoadBalancerKey(stack):
		if strings.Contains(main, `resource "aws_lb" "stack"`) {
			out["load_balancer"] = json.RawMessage(`{"arn":"` + ecsBalancer + `","security_group":"sg-0lb0000000000001","dns_name":"acme-prod-` + stack + `-1234567890.eu-west-1.elb.amazonaws.com","zone_id":"Z32O12XQLNTSW2"}`)
		}
	}
	return out, nil
}

const ecsTarget = "version: 2\ninstallation: acme\ntargets:\n  prod:\n    cloud: aws\n    account: \"123456789012\"\n    location: eu-west-1\n" +
	"    network: {vpc: vpc-0123456789abcdef0, privateSubnets: [subnet-0aaaaaaaaaaaaaaa1, subnet-0bbbbbbbbbbbbbbb2], publicSubnets: [subnet-0ccccccccccccccc3, subnet-0ddddddddddddddd4]}\n"

func ecsNotesFile(chartDir, rest string) string {
	return ecsTarget + "stacks:\n  notes:\n    target: prod\n    runsOn: ecs\n    release: " + chartDir + "\n" +
		"    profile: small\n    inputs: {address: notes.acme.com}\n    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n" + rest
}

func ecsSetup(t *testing.T) *fakeECS {
	t.Helper()
	needHelm(t)
	realServer(t)
	withPlatform(t, ecsPlatform{})
	t.Setenv("NOTES_DATABASE_URL", "mysql://notes:hunter2@db.acme.internal:3306/notes")
	return newFakeECS(t)
}

func TestECSRollsOutInOrder(t *testing.T) {
	f := ecsSetup(t)
	file := setup(t, ecsNotesFile(notesChart(t), ""))

	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{
		"runs on: ecs (runsOn)",
		"ECS cluster acme-prod: (none) → created, for the target's stacks",
		"host notes.acme.com: a certificate is requested from ACM",
		"ECS service acme-prod-notes-web:",
		"migration: a task of",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if len(f.events) > 0 {
		t.Fatalf("diff changed something: %v", f.events)
	}

	var progress strings.Builder
	oldProgress := stackProgress
	stackProgress = &progress
	t.Cleanup(func() { stackProgress = oldProgress })
	applied := mustCLI(t, "apply", "-f", file) + progress.String()
	want := []string{
		"create cluster acme-prod",
		"apply ecs-base.tfstate",
		"apply ecs-load-balancer.tfstate",
		"apply the needs",
		"apply services serving nothing",
		"write secret differently/acme/prod/notes",
		"run migration arn:aws:ecs:eu-west-1:123456789012:task-definition/migrate:1",
		"apply services serving notes-web@1",
		"wait for services",
		"record deployed 1.4.2",
	}
	if strings.Join(f.events, "\n") != strings.Join(want, "\n") {
		t.Errorf("the rollout:\n%s\nwant:\n%s", strings.Join(f.events, "\n"), strings.Join(want, "\n"))
	}
	// The needs make the stack identity, a role ECS tasks can take, before
	// any task definition names it as the task role.
	if !strings.Contains(f.needsMain, "ecs-tasks.amazonaws.com") {
		t.Errorf("the stack identity does not trust ECS tasks:\n%s", f.needsMain)
	}
	role := regexp.MustCompile(`task_role_arn\s+= "([^"]+)"`).FindAllStringSubmatch(f.main[ecs.StateKey("notes")], -1)
	if len(role) == 0 {
		t.Error("no task definition names a task role")
	}
	for _, m := range role {
		if !strings.HasPrefix(m[1], "arn:aws:iam::123456789012:role/") || !strings.Contains(f.needsMain, strings.TrimPrefix(m[1], "arn:aws:iam::123456789012:role/")) {
			t.Errorf("a task definition's role is %s, not the stack identity the needs make", m[1])
		}
	}
	// Every task definition names its image by digest, never by tag.
	images := regexp.MustCompile(`image\s+= "([^"]+)"`).FindAllStringSubmatch(f.main[ecs.StateKey("notes")], -1)
	if len(images) == 0 {
		t.Error("the services' configuration names no image")
	}
	for _, m := range images {
		if !strings.Contains(m[1], "@sha256:") {
			t.Errorf("a task definition runs %s, not a digest", m[1])
		}
	}
	// The secret's values went through a file only this user could read,
	// and never through an argument or the output.
	for _, mode := range f.secretFiles {
		if mode != 0o600 {
			t.Errorf("a secret was written from a file with mode %v", mode)
		}
	}
	if strings.Contains(strings.Join(f.ran, "\n")+out+applied, "hunter2") {
		t.Error("the database password is in a command line or the output")
	}
	var secret map[string]string
	if err := json.Unmarshal([]byte(f.secrets["differently/acme/prod/notes"]), &secret); err != nil {
		t.Fatal(err)
	}
	if secret["notes/DATABASE_URL"] != "mysql://notes:hunter2@db.acme.internal:3306/notes" || len(secret["notes/SESSION_SECRET"]) == 0 {
		t.Errorf("the secret holds %v", sortedKeysOf(secret))
	}
	main := f.main[ecs.StateKey("notes")]
	for _, want := range []string{`valueFrom = "${aws_secretsmanager_secret.stack.arn}:notes/DATABASE_URL::"`, `cluster_name = "acme-prod"`, "rollback = false",
		`load_balancer_arn = "` + ecsBalancer + `"`, `referenced_security_group_id = "sg-0lb0000000000001"`} {
		if !strings.Contains(main, want) {
			t.Errorf("the services configuration lacks %q", want)
		}
	}
	// The load balancer is made before the wait for the certificate, with
	// no listener; the listeners are the services configuration's.
	if lb := f.main[ecs.LoadBalancerKey("notes")]; !strings.Contains(lb, `resource "aws_lb" "stack"`) || strings.Contains(lb, "aws_lb_listener") || strings.Contains(main, `resource "aws_lb" `) {
		t.Errorf("the load balancer's configuration:\n%s", lb)
	}
	if !strings.Contains(applied, "Reached at acme-prod-notes-1234567890.eu-west-1.elb.amazonaws.com") {
		t.Errorf("apply does not say where the stack is reached:\n%s", applied)
	}
	if strings.Contains(main, "hunter2") || strings.Contains(f.main[ecs.BaseKey("notes")], "hunter2") {
		t.Error("a secret value is in a configuration, and so in its state")
	}

	// Applying again changes nothing in the cloud but what the tool
	// finds to change; diff says nothing is left.
	f.events = nil
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") && !strings.Contains(out, "no changes") && strings.Contains(out, "→") {
		t.Errorf("diff after apply:\n%s", out)
	}
}

// While ACM has not issued the certificate, apply has made the load
// balancer with no listener, says its address beside the validation
// record, and stops before the needs and the services.
func TestECSMakesTheLoadBalancerBeforeTheCertificateIsIssued(t *testing.T) {
	f := ecsSetup(t)
	f.certificate = "PENDING_VALIDATION"
	file := setup(t, ecsNotesFile(notesChart(t), ""))
	var progress strings.Builder
	oldProgress := stackProgress
	stackProgress = &progress
	t.Cleanup(func() { stackProgress = oldProgress })
	out, errOut, err := runCLI(t, "", "apply", "-f", file)
	said := out + errOut + progress.String()
	if err == nil || !strings.Contains(err.Error(), "the certificate for notes.acme.com is not issued yet") {
		t.Fatalf("apply with the certificate pending: %v\n%s", err, said)
	}
	if got := strings.Join(f.events, "; "); got != "create cluster acme-prod; apply ecs-base.tfstate; apply ecs-load-balancer.tfstate" {
		t.Errorf("before the certificate is issued apply did: %s", got)
	}
	for _, want := range []string{
		"waits for this DNS record: _x.notes.acme.com. CNAME _y.acm-validations.aws.",
		"Point notes.acme.com at the load balancer acme-prod-notes-1234567890.eu-west-1.elb.amazonaws.com too",
		"makes this record and the one to the load balancer in one review",
	} {
		if !strings.Contains(said, want) {
			t.Errorf("apply does not say %q:\n%s", want, said)
		}
	}
	if _, ok := f.main[ecs.StateKey("notes")]; ok {
		t.Error("the services configuration, which holds the listeners, was applied before the certificate was issued")
	}
}

// A managed database on ECS lets in the security group its needs make for
// the stack, and every task carries that group: the services, the
// schedules and the migration.
func TestECSTasksCarryTheGroupTheirDatabaseLetsIn(t *testing.T) {
	f := ecsSetup(t)
	f.managed = true
	file := setup(t, ecsTarget+"stacks:\n  notes:\n    target: prod\n    runsOn: ecs\n    release: "+notesChart(t)+"\n"+
		"    profile: small\n    inputs: {address: notes.acme.com}\n")

	out := mustCLI(t, "diff", "-f", file)
	for _, want := range []string{"database: Amazon RDS for MySQL", "security group acme-prod-notes-clients: made for the stack"} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if !strings.Contains(f.needsMain, `resource "aws_security_group" "differently_clients"`) {
		t.Errorf("the needs make no group for the stack:\n%s", f.needsMain)
	}

	applied := mustCLI(t, "apply", "-f", file)
	main := f.main[ecs.StateKey("notes")]
	if !strings.Contains(main, `clients = "`+ecsClients+`"`) || strings.Contains(main, "[local.tasks]") {
		t.Errorf("the services do not all carry the stack's clients group:\n%s", main)
	}
	var migration string
	for _, c := range f.ran {
		if strings.HasPrefix(c, "ecs run-task ") {
			migration = c
		}
	}
	if !strings.Contains(migration, ","+ecsClients+"]") {
		t.Errorf("the migration does not carry the stack's clients group: %s", migration)
	}
	if strings.Contains(strings.Join(f.ran, "\n")+out+applied+main, fakePassword) {
		t.Error("the database password is in a command line, the output or a configuration")
	}
	var secret map[string]string
	if err := json.Unmarshal([]byte(f.secrets["differently/acme/prod/notes"]), &secret); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(secret["notes/DATABASE_URL"], fakePassword+"@acme-notes-database.abc.eu-west-1.rds.amazonaws.com") {
		t.Errorf("the secret's DATABASE_URL does not reach the database: %v", sortedKeysOf(secret))
	}
}

// The tasks run in the network cloud apply recorded for the target, the
// one the needs read too, even when the file names another; the file's
// stands in only before anything is recorded, and with neither the stack
// is refused.
func TestECSRunsInTheNetworkTheNeedsJoin(t *testing.T) {
	f := ecsSetup(t)
	f.recorded = strings.Replace(ecsRecorded, "vpc-0123456789abcdef0", "vpc-0recorded000001", 1)
	mustCLI(t, "apply", "-f", setup(t, ecsNotesFile(notesChart(t), "")))
	if base := f.main[ecs.BaseKey("notes")]; !strings.Contains(base, `"vpc-0recorded000001"`) || strings.Contains(base, "vpc-0123456789abcdef0") {
		t.Errorf("the stack's group is not in the recorded network:\n%s", base)
	}

	f.recorded = ""
	file := strings.Replace(ecsNotesFile(notesChart(t), ""), "    network: {vpc: vpc-0123456789abcdef0", "    unused: {vpc: vpc-0123456789abcdef0", 1)
	file = strings.Replace(file, "    unused: ", "#", 1)
	out := mustCLI(t, "diff", "-f", setup(t, file))
	if !strings.Contains(out, "! stack/notes\n    target prod has no network yet. Run differently cloud apply for it first") {
		t.Errorf("a target with no network was not refused:\n%s", out)
	}
}

// A bucket's access key changes without a task left on a deleted key: the
// new key goes into the secret, every service starts tasks that read it,
// and only then are the user's other keys deleted. A rollout that fails
// deletes none.
func TestECSRetiresABucketsOldKeysOnlyAfterTheRollout(t *testing.T) {
	f := ecsSetup(t)
	f.bucket = true
	f.keys = []string{"AKIAOLDKEY0000000001"}
	f.migration = "1"
	file := setup(t, ecsTarget+"stacks:\n  notes:\n    target: prod\n    runsOn: ecs\n    release: "+notesWithFiles(t)+"\n"+
		"    profile: small\n    inputs: {address: notes.acme.com}\n    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n")
	deleted := func() []string {
		var out []string
		for _, e := range f.events {
			if id, ok := strings.CutPrefix(e, "delete access key "); ok {
				out = append(out, id)
			}
		}
		return out
	}
	if _, _, err := runCLI(t, "", "apply", "-f", file); err == nil {
		t.Fatal("apply passed with the migration failing")
	}
	if strings.Join(f.keys, ",") != "AKIAOLDKEY0000000001,AKIAMADE1" || len(deleted()) > 0 {
		t.Errorf("a failed rollout deleted a key: keys %v, events %v", f.keys, f.events)
	}

	// The rollout passes: the old key goes after the record, never before.
	f.migration, f.events = "0", nil
	mustCLI(t, "apply", "-f", file)
	if strings.Join(f.keys, ",") != "AKIAMADE1" || strings.Join(deleted(), ",") != "AKIAOLDKEY0000000001" ||
		slices.Index(f.events, "delete access key AKIAOLDKEY0000000001") < slices.Index(f.events, "record deployed 1.4.2") {
		t.Errorf("after the rollout: keys %v, events %v", f.keys, f.events)
	}

	// The secret loses the key: a new one is made and written, the service,
	// whose task definition stays the same, starts tasks that read it, and
	// the key before goes last.
	var secret map[string]string
	if err := json.Unmarshal([]byte(f.secrets["differently/acme/prod/notes"]), &secret); err != nil {
		t.Fatal(err)
	}
	delete(secret, "notes/S3_ACCESS_KEY_ID")
	delete(secret, "notes/S3_SECRET_ACCESS_KEY")
	b, _ := json.Marshal(secret)
	f.secrets["differently/acme/prod/notes"], f.events = string(b), nil
	applied := mustCLI(t, "apply", "-f", file)
	order := []string{"make access key AKIAMADE2", "write secret differently/acme/prod/notes", "restart ", "wait for services", "record deployed 1.4.2", "delete access key AKIAMADE1"}
	last := -1
	for _, want := range order {
		i := slices.IndexFunc(f.events, func(e string) bool { return strings.HasPrefix(e, want) })
		if i <= last {
			t.Errorf("%q is not after %q: %v", want, order[max(0, slices.Index(order, want)-1)], f.events)
		}
		last = i
	}
	if strings.Join(f.keys, ",") != "AKIAMADE2" {
		t.Errorf("after the rotation: keys %v", f.keys)
	}
	if strings.Contains(strings.Join(f.ran, "\n")+applied+f.main[ecs.StateKey("notes")], "wJalrMade") {
		t.Error("a secret access key is in a command line, the output or a configuration")
	}
}

func TestECSAFailedMigrationLeavesTheOldVersionServing(t *testing.T) {
	f := ecsSetup(t)
	mustCLI(t, "apply", "-f", setup(t, ecsNotesFile(notesChart(t), "")))
	before := f.serving[ecs.StateKey("notes")]

	f.events, f.migration = nil, "1"
	file := setup(t, ecsNotesFile(newerNotes(t, "1.5.0", ""), ""))
	_, _, err := runCLI(t, "", "apply", "-f", file)
	if err == nil || !strings.Contains(err.Error(), "the migration exited 1") || !strings.Contains(err.Error(), "The version before keeps serving") {
		t.Fatalf("want the migration's failure, got %v", err)
	}
	for _, e := range f.events {
		if strings.HasPrefix(e, "apply services serving") && !strings.Contains(e, servingWords(before)) {
			t.Errorf("the services moved after a failed migration: %v", f.events)
		}
		if e == "wait for services" {
			t.Errorf("the rollout went on after a failed migration: %v", f.events)
		}
	}
	var r ecsRelease
	if err := json.Unmarshal([]byte(f.objects["differently-acme-prod-123456789012-state/stacks/notes/ecs-release.json"]), &r); err != nil {
		t.Fatal(err)
	}
	if r.Status != "failed" || r.Version != "1.4.2" || r.Attempt != "1.5.0" || servingWords(r.Serving) != servingWords(before) {
		t.Errorf("the record after a failed migration: %+v", r)
	}

	// A migration whose container never started, because a container
	// before it (the one that puts a mounted Secret's files in place) did
	// not end well, has failed too, and says so.
	f.events, f.migration = nil, "None"
	_, _, err = runCLI(t, "", "apply", "-f", file)
	if err == nil || !strings.Contains(err.Error(), "the migration's container migrate never started: a container before it in the task did not end well") {
		t.Fatalf("want the migration that never started, got %v", err)
	}
	for _, e := range f.events {
		if e == "wait for services" {
			t.Errorf("the rollout went on after a migration that never started: %v", f.events)
		}
	}
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "last update: to 1.5.0, failed; 1.4.2 is still running") {
		t.Errorf("diff after a failed update:\n%s", out)
	}
}

// The circuit breaker goes back on its own when going back is safe, as
// every platform reads the chart (reversible): its migration can be
// undone, or it has none because it has no database.
func TestECSRollsBackOnItsOwnOnlyWhenTheMigrationCanBeUndone(t *testing.T) {
	for _, c := range []struct {
		name       string
		reversible bool
	}{{"cannot be undone", false}, {"can be undone", true}, {"no migration", true}} {
		t.Run(c.name, func(t *testing.T) {
			f := ecsSetup(t)
			dir := notesChart(t)
			file := ecsNotesFile(dir, "")
			switch c.name {
			case "can be undone":
				b, err := os.ReadFile(dir + "/stack.yaml")
				if err != nil {
					t.Fatal(err)
				}
				os.WriteFile(dir+"/stack.yaml", []byte(strings.Replace(string(b), "reversible: false", "reversible: true", 1)), 0o644)
			case "no migration":
				statelessNotesChart(t, dir, "")
				file = strings.Replace(file, "    needs:\n      database: {existing: env:NOTES_DATABASE_URL}\n", "", 1)
			}
			mustCLI(t, "apply", "-f", setup(t, file))
			main := f.main[ecs.StateKey("notes")]
			if got := strings.Contains(main, "rollback = true"); got != c.reversible {
				t.Errorf("%s: the circuit breaker rolls back = %v", c.name, got)
			}
		})
	}
}

func TestECSJoinsAnExistingClusterAndListenerAndChangesNeither(t *testing.T) {
	f := ecsSetup(t)
	listener := "arn:aws:elasticloadbalancing:eu-west-1:123456789012:listener/app/web/50dc6c495c0c9188/f2f7dc8efc522ab2"
	f.cluster = "ACTIVE"
	f.rules = [][2]string{{"arn:rule/theirs", "1000"}, {"arn:rule/ours", "1001"}, {"arn:rule/other-stack", "1002"}, {"arn:rule/outside", "7"}}
	f.ruleTags = map[string][2]string{"arn:rule/ours": {"acme", "notes"}, "arn:rule/other-stack": {"acme", "chat"}}

	file := strings.Replace(ecsNotesFile(notesChart(t), ""), "stacks:\n",
		"    existing: {ecsCluster: openwork-prod, listener: \""+listener+"\", listenerPriorities: 1000-1099}\nstacks:\n", 1)
	mustCLI(t, "apply", "-f", setup(t, file))
	if f.created {
		t.Error("a cluster was created, and the target names its own")
	}
	if f.applies[ecs.LoadBalancerKey("notes")] != 0 {
		t.Errorf("a load balancer of the stack's own was made, and the target names a listener:\n%s", f.main[ecs.LoadBalancerKey("notes")])
	}
	main := f.main[ecs.StateKey("notes")]
	for _, never := range []string{`resource "aws_lb" `, `resource "aws_lb_listener" `, `resource "aws_ecs_cluster"`} {
		if strings.Contains(main, never) {
			t.Errorf("the configuration makes %s", never)
		}
	}
	// 1000 is someone else's and 1002 another stack's; this stack's own
	// 1001 is free for it.
	if !strings.Contains(main, "priority     = 1001") || !strings.Contains(main, `cluster_name = "openwork-prod"`) || !strings.Contains(main, `listener_arn = "`+listener+`"`) {
		t.Errorf("the rules on the customer's listener:\n%s", main)
	}
}

// A stack whose rules move to a listener the target names takes its own
// load balancer away, after the services' configuration took the
// listeners off it.
func TestECSRemovesItsLoadBalancerOnceNothingIsOnIt(t *testing.T) {
	f := ecsSetup(t)
	mustCLI(t, "apply", "-f", setup(t, ecsNotesFile(notesChart(t), "")))
	if lb := f.main[ecs.LoadBalancerKey("notes")]; !strings.Contains(lb, `resource "aws_lb" "stack"`) {
		t.Fatalf("no load balancer of the stack's own:\n%s", lb)
	}
	listener := "arn:aws:elasticloadbalancing:eu-west-1:123456789012:listener/app/web/50dc6c495c0c9188/f2f7dc8efc522ab2"
	// An update, so apply has something to do on the stack.
	file := strings.Replace(ecsNotesFile(newerNotes(t, "1.5.0", ""), ""), "stacks:\n",
		"    existing: {listener: \""+listener+"\", listenerPriorities: 1000-1099}\nstacks:\n", 1)
	f.events = nil
	mustCLI(t, "apply", "-f", setup(t, file))
	events := strings.Join(f.events, "; ")
	if !strings.HasSuffix(events, "record deployed 1.5.0; apply ecs-load-balancer.tfstate") {
		t.Errorf("the load balancer must go after the listeners on it: %s", events)
	}
	if lb := f.main[ecs.LoadBalancerKey("notes")]; strings.Contains(lb, "resource ") {
		t.Errorf("the load balancer's configuration still makes:\n%s", lb)
	}
	// Once it is gone, the next update reads its state and changes nothing
	// there.
	file = strings.Replace(ecsNotesFile(newerNotes(t, "1.6.0", ""), ""), "stacks:\n",
		"    existing: {listener: \""+listener+"\", listenerPriorities: 1000-1099}\nstacks:\n", 1)
	f.events = nil
	mustCLI(t, "apply", "-f", setup(t, file))
	if events := strings.Join(f.events, "; "); !strings.Contains(events, "record deployed 1.6.0") || strings.Contains(events, "ecs-load-balancer") {
		t.Errorf("an apply after it was gone applied it again: %v", f.events)
	}
}

func TestECSStorageBackupDaysComeFromTheStack(t *testing.T) {
	ecsSetup(t)
	file := setup(t, ecsNotesFile(notesChart(t), "    storage: {backupDays: 91}\n"))
	out, _, _ := runCLI(t, "", "diff", "-f", file)
	if !strings.Contains(out, "storage.backupDays: 91; give 0 to keep no backups, or up to 90 days") {
		t.Errorf("want backupDays 91 refused:\n%s", out)
	}
	file = setup(t, ecsNotesFile(notesChart(t), "    storage: {backupDays: 0}\n"))
	if out, _, _ := runCLI(t, "", "diff", "-f", file); strings.Contains(out, "storage.backupDays") {
		t.Errorf("backupDays 0 keeps no backups and is allowed:\n%s", out)
	}
}

func TestECSHealthRollbackAndRemove(t *testing.T) {
	f := ecsSetup(t)
	mustCLI(t, "apply", "-f", setup(t, ecsNotesFile(notesChart(t), "")))
	first := servingWords(f.serving[ecs.StateKey("notes")])
	// 1.5.0 changes what the web service runs, so it gets a new task
	// definition.
	newer := newerNotes(t, "1.5.0", "")
	web := filepath.Join(newer, "templates", "web.yaml")
	b, err := os.ReadFile(web)
	if err != nil {
		t.Fatal(err)
	}
	line := "              value: {{ .Values.publicUrl | quote }}\n"
	if !strings.Contains(string(b), line) {
		t.Fatalf("web.yaml has no %q", line)
	}
	if err := os.WriteFile(web, []byte(strings.Replace(string(b), line, line+"            - name: NOTES_FEATURES\n              value: \"search\"\n", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	file := setup(t, ecsNotesFile(newer, ""))
	mustCLI(t, "apply", "-f", file)
	second := servingWords(f.serving[ecs.StateKey("notes")])
	if first == second {
		t.Fatalf("the update moved nothing: %s", first)
	}

	m, err := manifest.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	p := ecsPlatform{}
	at, err := p.Locate(context.Background(), m, "notes", m.Stacks["notes"])
	if err != nil {
		t.Fatal(err)
	}
	h, err := p.Health(context.Background(), at)
	if err != nil || len(h.Services) == 0 || len(h.Down()) > 0 {
		t.Errorf("health: %+v, %v", h, err)
	}

	// The record keeps the chart version that ran the task definitions
	// before, and a rollback installs it again.
	if r, err := at.ECS.release(context.Background(), "notes"); err != nil || r.Version != "1.5.0" || r.PreviousVersion != "1.4.2" {
		t.Fatalf("the record before the rollback: %+v, %v", r, err)
	}
	f.events = nil
	if err := p.Rollback(context.Background(), at); err != nil {
		t.Fatal(err)
	}
	if got := servingWords(f.serving[ecs.StateKey("notes")]); got != first {
		t.Errorf("after the rollback the services run %s, want %s", got, first)
	}
	r, err := at.ECS.release(context.Background(), "notes")
	if err != nil || servingWords(r.Serving) != first || r.Version != "1.4.2" || r.Attempt != "1.4.2" || r.PreviousVersion != "" || r.Status != "deployed" {
		t.Errorf("the record after the rollback: %+v, %v", r, err)
	}
	if installed, err := p.Installed(context.Background(), at, "notes"); err != nil || installed == nil || installed.version != "1.4.2" {
		t.Errorf("installed after the rollback: %+v, %v", installed, err)
	}

	f.events = nil
	base := f.applies[ecs.BaseKey("notes")]
	if err := p.Remove(context.Background(), at); err != nil {
		t.Fatal(err)
	}
	main := f.main[ecs.StateKey("notes")]
	for _, gone := range []string{"aws_ecs_service", "aws_ecs_task_definition", "aws_lb", "aws_iam_role\" \"execution"} {
		if strings.Contains(main, gone) {
			t.Errorf("after remove the configuration still has %s", gone)
		}
	}
	if !strings.Contains(main, `resource "aws_secretsmanager_secret" "stack"`) {
		t.Error("remove dropped the stack's secret, which holds its data")
	}
	if f.applies[ecs.BaseKey("notes")] != base {
		t.Error("remove applied the base, which the needs let in")
	}
	// The load balancer goes after the listeners on it.
	if strings.Join(f.events, "; ") != "apply services serving nothing; apply ecs-load-balancer.tfstate; forget the record" {
		t.Errorf("remove did %v", f.events)
	}
	if lb := f.main[ecs.LoadBalancerKey("notes")]; strings.Contains(lb, "resource ") {
		t.Errorf("after remove the load balancer's configuration still makes:\n%s", lb)
	}
	if r, err := at.ECS.release(context.Background(), "notes"); r != nil || err != nil {
		t.Errorf("the record after remove: %+v, %v", r, err)
	}
	keys := sortedKeysOf(f.serving)
	sort.Strings(keys)
}

// recreateNotes is the example chart with its web Deployment's strategy
// set to Recreate.
func recreateNotes(t *testing.T) string {
	t.Helper()
	dir := notesChart(t)
	path := filepath.Join(dir, "templates", "web.yaml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := strings.Replace(string(b), "spec:\n  replicas: {{ .Values.replicas }}\n", "spec:\n  strategy: {type: Recreate}\n  replicas: {{ .Values.replicas }}\n", 1)
	if out == string(b) {
		t.Fatal("the example chart's web Deployment no longer starts as this test expects")
	}
	if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// strategy: Recreate is kept on ECS: the service's tasks stop before the
// new ones start. A first install has nothing to stop; every change after
// it says the downtime and waits for a person to accept it.
func TestECSARecreateDeploymentIsDowntime(t *testing.T) {
	f := ecsSetup(t)
	chartDir := recreateNotes(t)
	file := setup(t, ecsNotesFile(chartDir, ""))
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "downtime:") {
		t.Fatalf("a first install says downtime:\n%s", out)
	}
	mustCLI(t, "apply", "-f", file)
	main := strings.Join(strings.Fields(f.main[ecs.StateKey("notes")]), " ")
	if n := strings.Count(main, "deployment_minimum_healthy_percent = 0 deployment_maximum_percent = 100"); n != 1 {
		t.Errorf("%d services stop their tasks first, want the web Deployment's alone:\n%s", n, f.main[ecs.StateKey("notes")])
	}

	setChartVersion(t, chartDir, "1.5.0")
	want := "    downtime: Deployment notes-web says strategy: Recreate: when this change rolls it, its tasks stop before the new ones start, so it does not answer in between\n"
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, want) {
		t.Errorf("the update's diff lacks %q:\n%s", want, out)
	}
	events := len(f.events)
	if _, _, err := runCLI(t, "", "apply", "-f", file); err == nil || !strings.Contains(err.Error(), "needs downtime") || len(f.events) != events {
		t.Errorf("an update with downtime was applied unaccepted: %v, %v", err, f.events[events:])
	}
	mustCLI(t, "apply", "-f", file, "--accept-downtime")
	if got := f.events[len(f.events)-1]; got != "record deployed 1.5.0" {
		t.Errorf("accepted, and the rollout ended with %q", got)
	}
}

// The identity a pull request takes reads everything of a stack but its
// secrets, the database's password included. diff goes on without them and
// names the stack after its list of changes; apply refuses before anything
// changes; and any other failure of the read still fails the diff.
func TestECSDiffGoesOnWithoutTheSecrets(t *testing.T) {
	f := ecsSetup(t)
	f.managed = true
	chartDir := notesChart(t)
	file := setup(t, ecsTarget+"stacks:\n  notes:\n    target: prod\n    runsOn: ecs\n    release: "+chartDir+"\n"+
		"    profile: small\n    inputs: {address: notes.acme.com}\n")

	f.denySecret = true
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, "+ stack/notes") || !strings.HasSuffix(out, secretsLine) {
		t.Fatalf("the first diff does not plan the stack and end with the secrets line:\n%s", out)
	}
	f.denySecret = false
	mustCLI(t, "apply", "-f", file)
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") || strings.Contains(out, "were not compared") {
		t.Fatalf("a diff after apply, as the identity that applied:\n%s", out)
	}

	// Nothing else differs: the stack is not a change, and diff says it
	// did not look. The same when only the database's password is refused.
	for _, deny := range []func(bool){func(on bool) { f.denySecret = on }, func(on bool) { f.denyPassword = on }} {
		deny(true)
		out := mustCLI(t, "diff", "-f", file)
		if strings.Contains(out, "stack/notes") || !strings.Contains(out, "The server matches") || !strings.HasSuffix(out, secretsLine) {
			t.Errorf("with nothing else changed, the diff is not \"matches\" followed by the secrets line:\n%s", out)
		}
		// What the CI job for pull requests runs.
		if out := mustCLI(t, "diff", "-f", file, "--stack", "notes", "--no-state-lock"); strings.Contains(out, "stack/notes") || !strings.HasSuffix(out, secretsLine) {
			t.Errorf("diff --stack notes --no-state-lock:\n%s", out)
		}
		deny(false)
	}

	// With something else to change the stack is listed for that alone,
	// and apply refuses before anything changes.
	f.denySecret = true
	setChartVersion(t, chartDir, "1.5.0")
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "~ stack/notes") || !strings.Contains(out, "1.5.0") || !strings.HasSuffix(out, secretsLine) || strings.Contains(out, fakePassword) {
		t.Errorf("the update's diff:\n%s", out)
	}
	events := len(f.events)
	if out, _, err := runCLI(t, "", "apply", "-f", file); err == nil || !strings.Contains(out, "may not read the secrets of stack notes on Amazon ECS on AWS Fargate, and only differently diff goes on without them") || len(f.events) != events {
		t.Errorf("apply without the secrets: %v, changed %v\n%s", err, f.events[events:], out)
	}

	// Another failure is not a refusal: the diff fails with it.
	f.denySecret = false
	f.secretFails = "An error occurred (InternalServiceError) when calling the GetSecretValue operation (reached max retries: 2): An error occurred on the server side."
	if out, _, err := runCLI(t, "", "diff", "-f", file); !strings.Contains(out, "InternalServiceError") || strings.Contains(out, "were not compared") {
		t.Errorf("a failed read was taken for a refusal: %v\n%s", err, out)
	}
}

// notesWithAVolume is the example chart with a part, "disk", that keeps
// files on a volume and takes over as any Deployment does, so every
// container service runs it.
func notesWithAVolume(t *testing.T) string {
	t.Helper()
	dir := notesWithADiskPart(t)
	editChart(t, dir, "templates/disk.yaml", "  strategy: {type: Recreate}\n", "")
	return dir
}

// How long the volume's backups are kept is no chart value, so comparing
// the values never showed a change to it: the old days stayed and diff had
// nothing to say. The record keeps the days applied.
func TestECSDiffSeesTheBackupDaysChange(t *testing.T) {
	f := ecsSetup(t)
	chartDir := notesWithAVolume(t)
	file := setup(t, ecsNotesFile(chartDir, "    parts: [disk]\n"))
	mustCLI(t, "apply", "-f", file)
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Fatalf("a diff after apply:\n%s", out)
	}
	for _, c := range []struct{ days, line, applied string }{
		{"30", "storage.backupDays: 7 → 30", "delete_after = 30"},
		{"0", "storage.backupDays: 30 → 0 (no backups)", "It is not backed up"},
	} {
		changed := setup(t, ecsNotesFile(chartDir, "    parts: [disk]\n    storage: {backupDays: "+c.days+"}\n"))
		if out := mustCLI(t, "diff", "-f", changed); !strings.Contains(out, "~ stack/notes") || !strings.Contains(out, c.line) {
			t.Errorf("backupDays %s, the diff lacks %q:\n%s", c.days, c.line, out)
		}
		mustCLI(t, "apply", "-f", changed)
		if main := f.main[ecs.StateKey("notes")]; !strings.Contains(main, c.applied) {
			t.Errorf("backupDays %s was not applied (%q):\n%s", c.days, c.applied, main)
		}
		if out := mustCLI(t, "diff", "-f", changed); strings.Contains(out, "stack/notes") {
			t.Errorf("backupDays %s, a diff after apply:\n%s", c.days, out)
		}
	}
}

// What diff says of a registry sign-in on a container service.
const (
	registryWritten = "registry sign-in: written for registry.example.com from registry.username and registry.password"
	registryChanged = "registry sign-in: the sign-in to registry.example.com changed"
)

// A rotated registry token is a change: the tasks pull with the sign-in
// Secrets Manager keeps, which only an apply writes. Before, diff compared
// it on a cluster alone, and on a container service the old token stayed
// until a pull failed.
func TestECSDiffSeesARotatedRegistryToken(t *testing.T) {
	f := ecsSetup(t)
	file := setup(t, ecsNotesFile(notesChart(t), "    registry: {host: registry.example.com, username: env:REGISTRY_USER, password: env:REGISTRY_TOKEN}\n"))

	t.Setenv("REGISTRY_USER", "acme-bot")
	t.Setenv("REGISTRY_TOKEN", "token-one")
	if out := mustCLI(t, "diff", "-f", file); !strings.Contains(out, registryWritten) {
		t.Errorf("the first diff lacks %q:\n%s", registryWritten, out)
	}
	mustCLI(t, "apply", "-f", file)
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Fatalf("a diff after apply:\n%s", out)
	}

	t.Setenv("REGISTRY_TOKEN", "token-two")
	out := mustCLI(t, "diff", "-f", file)
	if !strings.Contains(out, "~ stack/notes") || !strings.Contains(out, registryChanged) || strings.Contains(out, "token-") {
		t.Errorf("the diff after the token was rotated:\n%s", out)
	}
	// An identity that may not read it says so, and the stack is no change.
	f.denySecret = true
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") || !strings.HasSuffix(out, secretsLine) {
		t.Errorf("the diff without the right to read the sign-in:\n%s", out)
	}
	f.denySecret = false
	mustCLI(t, "apply", "-f", file)
	if kept := f.secrets["differently/acme/prod/notes/registry"]; !strings.Contains(kept, "token-two") {
		t.Errorf("apply did not write the new token: %d bytes kept", len(kept))
	}
	if out := mustCLI(t, "diff", "-f", file); strings.Contains(out, "stack/notes") {
		t.Errorf("a diff after the new token was applied:\n%s", out)
	}
}

// A registry password whose reference cannot be read where diff runs is
// treated as a need's reference is, and no other way: before the first
// install neither is read and diff describes the stack; once installed
// each is the stack's problem, in the same words, and diff goes on to the
// rest of the file.
func TestECSAnUnreadableRegistryReferenceIsANeedsReference(t *testing.T) {
	ecsSetup(t)
	t.Setenv("REGISTRY_USER", "acme-bot")
	t.Setenv("REGISTRY_TOKEN", "token-one")
	database := os.Getenv("NOTES_DATABASE_URL")
	file := setup(t, ecsNotesFile(notesChart(t), "    registry: {host: registry.example.com, username: env:REGISTRY_USER, password: env:REGISTRY_TOKEN}\n"))
	unset := func(name, value string) string {
		t.Helper()
		t.Setenv(name, "")
		out, _, _ := runCLI(t, "", "diff", "-f", file)
		t.Setenv(name, value)
		return out
	}

	for _, name := range []string{"NOTES_DATABASE_URL", "REGISTRY_TOKEN"} {
		value := map[string]string{"NOTES_DATABASE_URL": database, "REGISTRY_TOKEN": "token-one"}[name]
		if out := unset(name, value); !strings.Contains(out, "+ stack/notes") || !strings.Contains(out, registryWritten) || strings.Contains(out, "is empty") {
			t.Errorf("before the first install, with %s unset:\n%s", name, out)
		}
	}
	mustCLI(t, "apply", "-f", file)
	for name, want := range map[string]string{
		"NOTES_DATABASE_URL": "needs.database.existing: environment variable NOTES_DATABASE_URL is empty",
		"REGISTRY_TOKEN":     "registry.password: environment variable REGISTRY_TOKEN is empty",
	} {
		value := map[string]string{"NOTES_DATABASE_URL": database, "REGISTRY_TOKEN": "token-one"}[name]
		if out := unset(name, value); !strings.Contains(out, "! stack/notes") || !strings.Contains(out, want) || !strings.Contains(out, "1 that cannot be applied.") {
			t.Errorf("installed, with %s unset, the diff lacks %q:\n%s", name, want, out)
		}
	}
}

// Off a cluster a stack is described without a cluster's words: no
// namespace on its first line, and a stored secret is copied "to where the
// application reads it", not "into the cluster". The guard behind the
// planner's refusal of a need in a container says the platform by its
// title.
func TestECSDescribesAStackWithoutAClustersWords(t *testing.T) {
	ecsSetup(t)
	file := setup(t, ecsNotesFile(notesChart(t), ""))
	out, _, err := runCLI(t, "", "diff", "-f", file)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "on target prod (ECS cluster acme-prod in eu-west-1)\n") || strings.Contains(out, "namespace") {
		t.Errorf("a stack on ECS has no namespace to name:\n%s", out)
	}

	stored := setup(t, strings.Replace(ecsNotesFile(notesChart(t), ""), "env:NOTES_DATABASE_URL", "secret:notes-db", 1))
	out, _, _ = runCLI(t, "", "diff", "-f", stored)
	if !strings.Contains(out, "a stored secret can be written to the server and never read back, so apply cannot copy it to where the application reads it") || strings.Contains(out, "into the cluster") {
		t.Errorf("a stored secret on ECS:\n%s", out)
	}

	if got := containerNeedOffACluster("cache", "redis", platform.ECS).Error(); got != "needs.cache: a redis in a container runs beside the application on its Kubernetes cluster, and this stack runs on Amazon ECS on AWS Fargate" {
		t.Errorf("the guard: %s", got)
	}
}
