// Package release checks scripts/release-prep.sh, which makes the edits of a
// release candidate's prep pull request and checks that the files naming the
// current release agree on it. Each test runs the script in a throwaway git
// repository holding a copy of the files it lists, renamed to a made-up
// release, and a changelog and readiness page written here.
package release

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const (
	chart  = "deploy/helm/differently/Chart.yaml"
	page   = "docs/release/v2.3.4-readiness.md"
	marker = "TODO(release-prep)"
	// A file outside the list naming the current release, as test fixtures
	// in cmd/ and internal/ do.
	fixture = "cmd/differently/fixture_test.go"
)

// listed returns the files the script edits, as the script lists them.
func listed(t *testing.T) []string {
	t.Helper()
	out, err := exec.Command("sh", filepath.Join("..", "..", "scripts", "release-prep.sh"), "--files").Output()
	if err != nil {
		t.Fatalf("release-prep.sh --files: %v", err)
	}
	files := strings.Fields(string(out))
	if len(files) != 18 {
		t.Fatalf("release-prep.sh lists %d files, want 18: %q", len(files), files)
	}
	return files
}

var appVersion = regexp.MustCompile(`(?m)^appVersion: "(.*)"$`)

// listedFile is the repository's own copy of a listed file, naming release v
// where it names the current release, with a history line at the end.
func listedFile(t *testing.T, name, v string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", chart))
	if err != nil {
		t.Fatal(err)
	}
	m := appVersion.FindSubmatch(b)
	if m == nil {
		t.Fatalf("%s has no appVersion", chart)
	}
	body, err := os.ReadFile(filepath.Join("..", "..", name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(body), string(m[1]), v) + history(v)
}

// history is a line naming release v as a past one, which a prep leaves as
// it is: it is at no spot, and some of its versions hold v in a longer one.
func history(v string) string {
	return "# History: v" + v + " was verified; see v" + v + "-rc.1, v" + v + "-readiness.md, v1" + v + " and v" + v + "0.\n"
}

const changelog = "# Changelog\n\n## [Unreleased] — on `pre-release`\n\n### Fixed\n\n- Something.\n\n"

const readiness = `# Differently v2.3.4 release readiness

RC.9 is the candidate for agents. RC.8 was the candidate for domains.

## v2.3.4-rc.9 preparation

Agents.
`

type repo struct {
	t      *testing.T
	dir    string
	origin string // a bare repository, the clone's origin
	env    []string
}

// newRepo makes a repository whose listed files name cur, tagged vcur, with
// commits after the tag: a pull request's squash commit, a merge of a side
// branch and a commit pushed without a pull request. Its pre-release is
// pushed to its origin, without the tags.
func newRepo(t *testing.T, cur string) *repo {
	t.Helper()
	home := t.TempDir()
	gitconfig := filepath.Join(home, "gitconfig")
	if err := os.WriteFile(gitconfig, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r := &repo{t: t, dir: t.TempDir(), origin: t.TempDir(), env: append(os.Environ(),
		"GIT_CONFIG_GLOBAL="+gitconfig, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")}

	script, err := os.ReadFile(filepath.Join("..", "..", "scripts", "release-prep.sh"))
	if err != nil {
		t.Fatal(err)
	}
	r.write("scripts/release-prep.sh", string(script))
	for _, f := range listed(t) {
		r.write(f, listedFile(t, f, cur))
	}
	heading := "## [" + cur + "] — release candidate\n\n- Older.\n"
	if !strings.Contains(cur, "-rc.") {
		heading = "## [" + cur + "] — 2027-01-04\n\n- Older.\n"
	} else {
		r.write(page, readiness)
	}
	r.write("CHANGELOG.md", changelog+heading)
	r.write(fixture, "package main\n\nconst example = \"v"+cur+"\"\n")

	r.git("init", "-q", "-b", "pre-release")
	r.commit("chore(release): prepare v" + cur + " (#10)")
	r.git("tag", "v"+cur)
	r.write("notes.txt", "one\n")
	r.commit("feat(cli): one thing (#11)")
	r.git("switch", "-q", "-c", "side")
	r.write("side.txt", "side\n")
	r.commit("docs: side work")
	r.git("switch", "-q", "pre-release")
	r.git("merge", "-q", "--no-ff", "-m", "chore: merge side into pre-release", "side")
	r.write("notes.txt", "two\n")
	r.commit("docs: a direct commit")
	r.git("init", "-q", "--bare", r.origin)
	r.git("remote", "add", "origin", r.origin)
	r.git("push", "-q", "origin", "pre-release")
	return r
}

func (r *repo) write(name, body string) {
	r.t.Helper()
	path := filepath.Join(r.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) read(name string) string {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, name))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

func (r *repo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = r.dir, r.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func (r *repo) commit(msg string) {
	r.t.Helper()
	r.git("add", "-A")
	r.git("commit", "-q", "-m", msg)
}

// run runs the script copied into the repository.
func (r *repo) run(args ...string) (string, error) {
	r.t.Helper()
	cmd := exec.Command("sh", append([]string{"scripts/release-prep.sh"}, args...)...)
	cmd.Dir, cmd.Env = r.dir, r.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// state is everything a refused prep must leave as it was.
func (r *repo) state() string {
	r.t.Helper()
	return r.git("status", "--porcelain") + r.git("diff") + r.git("tag", "-l")
}

func TestPrepare(t *testing.T) {
	t.Parallel()
	r := newRepo(t, "2.3.4-rc.9")
	out, err := r.run("v2.3.4-rc.10")
	if err != nil {
		t.Fatalf("prep failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Prepared v2.3.4-rc.10 from v2.3.4-rc.9") {
		t.Errorf("output does not say what was prepared:\n%s", out)
	}

	for _, f := range listed(t) {
		orig, got := listedFile(t, f, "2.3.4-rc.9"), r.read(f)
		if !strings.Contains(got, "2.3.4-rc.10") {
			t.Errorf("%s does not name 2.3.4-rc.10", f)
		}
		if back := strings.ReplaceAll(got, "2.3.4-rc.10", "2.3.4-rc.9"); back != orig {
			t.Errorf("%s changed more than its version", f)
		}
		if !strings.HasSuffix(got, history("2.3.4-rc.9")) {
			t.Errorf("%s: the history line changed:\n%s", f, got[strings.LastIndex(got[:len(got)-1], "\n")+1:])
		}
	}
	if !strings.Contains(r.read(chart), "\nappVersion: \"2.3.4-rc.10\"\n") {
		t.Errorf("%s does not name 2.3.4-rc.10 as its appVersion", chart)
	}
	if !strings.Contains(out, "These lines still name v2.3.4-rc.9") || !strings.Contains(out, "install.sh:") {
		t.Errorf("output does not list the lines that still name v2.3.4-rc.9:\n%s", out)
	}
	if strings.Contains(out, "more than once") {
		t.Errorf("output claims repeated headings in a changelog without any:\n%s", out)
	}
	if got := r.read(fixture); !strings.Contains(got, `"v2.3.4-rc.9"`) {
		t.Errorf("%s, outside the list, changed:\n%s", fixture, got)
	}

	wantLog := changelog + "## [2.3.4-rc.10] — release candidate\n\n"
	if got := r.read("CHANGELOG.md"); !strings.HasPrefix(got, "# Changelog\n\n## [Unreleased] — on `pre-release`\n\n## [2.3.4-rc.10] — release candidate\n\n### Fixed\n") ||
		!strings.Contains(got, "## [2.3.4-rc.9] — release candidate") {
		t.Errorf("CHANGELOG.md:\n%s\nwant the new heading right under Unreleased, as in:\n%s", got, wantLog)
	}

	got := r.read(page)
	for _, want := range []string{
		"# Differently v2.3.4 release readiness\n\nRC.10 is the candidate for " + marker + ". RC.9 was the candidate for agents. RC.8 was the candidate for domains.\n\n## v2.3.4-rc.10 preparation\n\n",
		"Merged since v2.3.4-rc.9 ([compare](https://github.com/different-ai/differently/compare/v2.3.4-rc.9...v2.3.4-rc.10)):\n\n" +
			"- feat(cli): one thing ([#11](https://github.com/different-ai/differently/pull/11))\n" +
			"- docs: a direct commit\n\n",
		"Not verified in this candidate: " + marker + ".\n\n## v2.3.4-rc.9 preparation\n\nAgents.\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("%s does not contain\n%s\nin:\n%s", page, want, got)
		}
	}
	for _, unwanted := range []string{"side work", "merge side", "#10"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("%s lists %q, which is not a commit merged into pre-release since the tag:\n%s", page, unwanted, got)
		}
	}

	out, err = r.run("--check")
	if err == nil || !strings.Contains(out, page+" still says "+marker) {
		t.Errorf("--check passed with the stub unfinished: %v\n%s", err, out)
	}
	r.write(page, strings.ReplaceAll(got, marker, "done"))
	if out, err := r.run("--check"); err != nil || !strings.Contains(out, "the 18 files name 2.3.4-rc.10") {
		t.Errorf("--check after finishing the stub: %v\n%s", err, out)
	}
	if strings.Contains(r.git("tag", "-l"), "v2.3.4-rc.10") {
		t.Error("the script tagged the release")
	}
}

func TestPrepareRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		version string
		setup   func(*repo)
		want    []string
	}{
		{name: "no leading v", version: "2.3.4-rc.10", want: []string{"name the release as its tag"}},
		{name: "skips a candidate", version: "v2.3.4-rc.11", want: []string{"v2.3.4-rc.11 does not follow v2.3.4-rc.9", "the next is v2.3.4-rc.10"}},
		{name: "the current release", version: "v2.3.4-rc.9", want: []string{"does not follow v2.3.4-rc.9"}},
		{name: "another version", version: "v2.3.5-rc.1", want: []string{"does not follow v2.3.4-rc.9"}},
		{name: "a final release", version: "v2.3.4", want: []string{"is not a release candidate"}},
		{name: "a leading zero", version: "v2.3.4-rc.010", want: []string{"is not a release candidate"}},
		{name: "not a version", version: "vnext", want: []string{"is not a release candidate"}},
		{name: "a changed file", version: "v2.3.4-rc.10",
			setup: func(r *repo) { r.write("README.md", "edited\n") },
			want:  []string{"the working tree is not clean", "README.md"}},
		{name: "an untracked file", version: "v2.3.4-rc.10",
			setup: func(r *repo) { r.write("scratch.txt", "x\n") },
			want:  []string{"the working tree is not clean", "scratch.txt"}},
		{name: "already tagged", version: "v2.3.4-rc.10",
			setup: func(r *repo) { r.git("tag", "v2.3.4-rc.10") },
			want:  []string{"v2.3.4-rc.10 is already tagged"}},
		{name: "no previous tag", version: "v2.3.4-rc.10",
			setup: func(r *repo) { r.git("tag", "-d", "v2.3.4-rc.9") },
			want:  []string{"the tag v2.3.4-rc.9 is not in this checkout", "git fetch origin --tags"}},
		{name: "previous tag on another branch", version: "v2.3.4-rc.10",
			setup: func(r *repo) {
				r.git("tag", "-d", "v2.3.4-rc.9")
				r.git("switch", "-q", "--orphan", "elsewhere")
				r.write("other.txt", "x\n")
				r.commit("other")
				r.git("tag", "v2.3.4-rc.9")
				r.git("switch", "-q", "-f", "pre-release")
				r.git("clean", "-qfd")
			},
			want: []string{"v2.3.4-rc.9 is not in this branch's history"}},
		{name: "behind origin's pre-release", version: "v2.3.4-rc.10",
			setup: func(r *repo) {
				// Someone else merges a pull request after this clone fetched.
				other := filepath.Join(r.t.TempDir(), "other")
				r.git("clone", "-q", "-b", "pre-release", r.origin, other)
				r.git("-C", other, "commit", "-q", "--allow-empty", "-m", "fix(cli): merged later (#12)")
				r.git("-C", other, "push", "-q", "origin", "pre-release")
			},
			want: []string{"does not hold the tip of origin/pre-release", `"fix(cli): merged later (#12)"`, "rebase onto it"}},
		{name: "origin cannot be fetched", version: "v2.3.4-rc.10",
			setup: func(r *repo) { r.git("remote", "set-url", "origin", filepath.Join(r.t.TempDir(), "gone")) },
			want:  []string{"could not fetch pre-release from origin"}},
		{name: "a file missed by the last prep", version: "v2.3.4-rc.10",
			setup: func(r *repo) {
				r.write("docs/deploy/day-2.md", listedFile(t, "docs/deploy/day-2.md", "2.3.4-rc.8"))
				r.commit("docs: an old version")
			},
			want: []string{
				"docs/deploy/day-2.md:",
				" names 2.3.4-rc.8, not 2.3.4-rc.9",
				"fix the files above before preparing v2.3.4-rc.10",
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t, "2.3.4-rc.9")
			if tc.setup != nil {
				tc.setup(r)
			}
			before := r.state()
			out, err := r.run(tc.version)
			if err == nil {
				t.Fatalf("prep of %s succeeded:\n%s", tc.version, out)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("output does not say %q:\n%s", want, out)
				}
			}
			if after := r.state(); after != before {
				t.Errorf("a refused prep changed the checkout:\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

// Merging pull requests one after another leaves a heading such as
// "### Added" once for each under Unreleased; the prep makes it one, keeping
// every entry in order, and leaves released sections as they are.
func TestPrepareMergesRepeatedHeadings(t *testing.T) {
	t.Parallel()
	r := newRepo(t, "2.3.4-rc.9")
	const released = `## [2.3.4-rc.9] — release candidate

### Added

- Older one.

### Added

- Older two.
`
	r.write("CHANGELOG.md", `# Changelog

## [Unreleased] — on pre-release

### Added

- **First.** It takes
  two lines.

### Fixed

- Fix one.

### Added

- Second.

- Third.

### Changed

- Change.

### Fixed

- Fix two.

### Added

- Fourth.

`+released)
	r.commit("docs: entries from three pull requests")
	r.git("push", "-q", "origin", "pre-release")

	out, err := r.run("v2.3.4-rc.10")
	if err != nil {
		t.Fatalf("prep failed: %v\n%s", err, out)
	}
	want := `# Changelog

## [Unreleased] — on pre-release

## [2.3.4-rc.10] — release candidate

### Added

- **First.** It takes
  two lines.

- Second.

- Third.

- Fourth.

### Fixed

- Fix one.

- Fix two.

### Changed

- Change.

` + released
	if got := r.read("CHANGELOG.md"); got != want {
		t.Errorf("CHANGELOG.md:\n%s\nwant:\n%s", got, want)
	}
	if !strings.Contains(out, "### Added (3), ### Fixed (2).") {
		t.Errorf("output does not name the headings it merged:\n%s", out)
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(*repo)
		want  string
	}{
		{name: "one release", want: "release-versions: the 18 files name 2.3.4-rc.9"},
		{name: "one spot left at the candidate before",
			setup: func(r *repo) {
				r.write("install.sh", strings.Replace(listedFile(t, "install.sh", "2.3.4-rc.9"), "v2.3.4-rc.9", "v2.3.4-rc.8", 1))
			},
			want: " names 2.3.4-rc.8, not 2.3.4-rc.9"},
		{name: "a file naming another release",
			setup: func(r *repo) {
				r.write("site/src/pages/index.astro", listedFile(t, "site/src/pages/index.astro", "2.3.4-rc.90"))
			},
			want: "site/src/pages/index.astro:"},
		{name: "a reworded page",
			setup: func(r *repo) {
				r.write("README.md", strings.Replace(listedFile(t, "README.md", "2.3.4-rc.9"), "Pre-release (", "Prerelease (", 1))
			},
			want: "README.md: no line matches"},
		{name: "a missing file",
			setup: func(r *repo) { os.Remove(filepath.Join(r.dir, "sdk/python/README.md")) },
			want:  "sdk/python/README.md is missing"},
		{name: "the SDK's own entry in its lockfile",
			setup: func(r *repo) {
				const lock = "sdk/typescript/package-lock.json"
				body := listedFile(t, lock, "2.3.4-rc.9")
				i := strings.LastIndex(body[:strings.Index(body, `"devDependencies"`)], "2.3.4-rc.9")
				r.write(lock, body[:i]+"2.3.4-rc.8"+body[i+len("2.3.4-rc.9"):])
			},
			want: "package-lock.json names 2.3.4-rc.8 for the SDK, not 2.3.4-rc.9"},
		{name: "no changelog heading",
			setup: func(r *repo) { r.write("CHANGELOG.md", changelog) },
			want:  `CHANGELOG.md has no "## [2.3.4-rc.9]" heading`},
		{name: "no readiness section",
			setup: func(r *repo) { r.write(page, strings.Replace(readiness, "## v2.3.4-rc.9", "## v2.3.4-rc.8", 1)) },
			want:  `has no "## v2.3.4-rc.9 preparation" section`},
		{name: "no readiness intro",
			setup: func(r *repo) { r.write(page, strings.Replace(readiness, "RC.9 is", "RC.9 was", 1)) },
			want:  `has no intro line starting "RC.9 is the candidate for"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t, "2.3.4-rc.9")
			if tc.setup != nil {
				tc.setup(r)
			}
			out, err := r.run("--check")
			if (err == nil) != (tc.setup == nil) {
				t.Errorf("--check: %v\n%s", err, out)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("--check does not say %q:\n%s", tc.want, out)
			}
		})
	}
}

// After a final release, the next candidate is the first of a new version,
// whose readiness page the script starts.
func TestFirstCandidateAfterARelease(t *testing.T) {
	t.Parallel()
	for version, ok := range map[string]bool{
		"v2.3.5-rc.1": true,
		"v2.4.0-rc.1": true,
		"v3.0.0-rc.1": true,
		"v2.4.1-rc.1": false,
		"v2.4.0-rc.2": false,
		"v2.3.4-rc.1": false,
	} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t, "2.3.4")
			if out, err := r.run("--check"); err != nil {
				t.Fatalf("--check on a final release: %v\n%s", err, out)
			}
			out, err := r.run(version)
			if !ok {
				if err == nil || !strings.Contains(out, "does not follow v2.3.4") {
					t.Errorf("prep of %s after v2.3.4: %v\n%s", version, err, out)
				}
				return
			}
			if err != nil {
				t.Fatalf("prep of %s after v2.3.4: %v\n%s", version, err, out)
			}
			v := strings.TrimPrefix(version, "v")
			core := strings.TrimSuffix(v, "-rc.1")
			got := r.read("docs/release/v" + core + "-readiness.md")
			wantStart := "# Differently v" + core + " release readiness\n\nRC.1 is the candidate for " + marker + ".\n\n## " + version + " preparation\n\n"
			if !strings.HasPrefix(got, wantStart) || !strings.HasSuffix(got, "Not verified in this candidate: "+marker+".\n") {
				t.Errorf("new readiness page:\n%s\nwant it to start with:\n%s", got, wantStart)
			}
			if !strings.Contains(r.read(chart), "\nappVersion: \""+v+"\"\n") {
				t.Errorf("%s does not name %s as its appVersion", chart, v)
			}
			if got := r.read("README.md"); !strings.HasSuffix(got, history("2.3.4")) {
				t.Errorf("README.md: the history line naming v2.3.4-rc.1 and v2.3.4-readiness.md changed")
			}
		})
	}
}
