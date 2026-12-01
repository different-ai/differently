package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/different-ai/differently/pkg/api"
)

const (
	MaxFiles     = 256
	MaxFileSize  = 4 << 20
	MaxTotalSize = 64 << 20
)

var (
	segment = regexp.MustCompile(`^[A-Za-z0-9_.@+ -]{1,120}$`)
	digest  = regexp.MustCompile(`^[a-f0-9]{64}$`)
	label   = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
)

func SafeLabel(s string) bool { return label.MatchString(s) }

func relative(p string) bool {
	if p == "" || len(p) > 400 {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "." || part == ".." || !segment.MatchString(part) {
			return false
		}
	}
	return true
}

func ValidDirectory(p string) bool {
	return strings.HasPrefix(p, "/") && relative(p[1:]) && strings.Count(p, "/") >= 2
}

func SHA(data []byte) string {
	d := sha256.Sum256(data)
	return hex.EncodeToString(d[:])
}

// Normalize validates and canonicalizes a manifest before it reaches storage or a worker.
func Normalize(m api.WorkspaceManifest) (api.WorkspaceManifest, error) {
	if m.Version != 1 || len(m.Files) > MaxFiles {
		return m, api.Errorf(api.CodeInvalidRequest, "expected a version 1 workspace manifest with up to %d files", MaxFiles)
	}
	m.Files = append([]api.WorkspaceFile{}, m.Files...)
	slices.SortFunc(m.Files, func(a, b api.WorkspaceFile) int { return strings.Compare(a.Path, b.Path) })
	paths := map[string]bool{}
	digests := map[string]int64{}
	var total int64
	for _, file := range m.Files {
		if !relative(file.Path) || paths[file.Path] || !digest.MatchString(file.SHA256) || file.Size < 0 || file.Size > MaxFileSize {
			return m, api.Errorf(api.CodeInvalidRequest, "invalid or duplicate workspace manifest entry")
		}
		for parent := path.Dir(file.Path); parent != "."; parent = path.Dir(parent) {
			if paths[parent] {
				return m, api.Errorf(api.CodeInvalidRequest, "a workspace file cannot also be a directory")
			}
		}
		if file.Mode != 0600 && file.Mode != 0644 && file.Mode != 0700 && file.Mode != 0755 {
			return m, api.Errorf(api.CodeInvalidRequest, "unsupported workspace file mode (use 0600, 0644, 0700 or 0755)")
		}
		if size, ok := digests[file.SHA256]; ok && size != file.Size {
			return m, api.Errorf(api.CodeInvalidRequest, "inconsistent size for a workspace SHA-256")
		}
		total += file.Size
		paths[file.Path] = true
		digests[file.SHA256] = file.Size
	}
	if total > MaxTotalSize {
		return m, api.Errorf(api.CodeInvalidRequest, "workspace manifest exceeds %d bytes", MaxTotalSize)
	}
	return m, nil
}

func verify(file api.WorkspaceFile, data []byte) error {
	if int64(len(data)) != file.Size || SHA(data) != file.SHA256 {
		return fmt.Errorf("workspace blob does not match its declared size and SHA-256")
	}
	return nil
}
