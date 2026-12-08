package manifest

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/different-ai/differently/internal/chart"
)

var (
	// GitHubRepository is owner/name as GitHub allows them: never a
	// wildcard, so a cloud's trust names one repository.
	GitHubRepository = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})/[A-Za-z0-9._-]{1,100}$`)
	// CIBranch is a branch name git accepts, without the characters a
	// pattern would read as a wildcard.
	CIBranch = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
)

// CIBranchProblem says what is wrong with a branch a stack's CI applies,
// "" when nothing is.
func CIBranchProblem(b string) string {
	if !CIBranch.MatchString(b) || strings.Contains(b, "..") || strings.Contains(b, "//") ||
		strings.HasSuffix(b, "/") || strings.HasSuffix(b, ".lock") || strings.HasPrefix(b, "refs/") {
		return fmt.Sprintf("%q is not a branch name such as main (no refs/, no wildcard)", b)
	}
	return ""
}

// StackCIProblems is what is wrong with a stack's ci block, known from the
// file alone (docs/stacks/ci.md).
func StackCIProblems(s chart.Stack) []string {
	c := s.CI
	if c == nil {
		return nil
	}
	var bad []string
	if !GitHubRepository.MatchString(c.GitHub) {
		bad = append(bad, fmt.Sprintf("ci.github: the repository as owner/name, such as acme/infra, not %q", c.GitHub))
	}
	if c.Branch != "" {
		if p := CIBranchProblem(c.Branch); p != "" {
			bad = append(bad, "ci.branch: "+p)
		}
	}
	// One or the other: a stack the updater moves within its range is not
	// also deployed from a repository, or each would undo the other.
	if s.Updates != nil && s.Updates.Auto {
		bad = append(bad, "ci: the stack is deployed from its repository, and updates.auto has the updater move it too; a stack uses one or the other: remove updates.auto, or remove ci")
	}
	return bad
}
