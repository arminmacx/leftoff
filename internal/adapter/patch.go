package adapter

import (
	"path/filepath"
	"strings"
)

// MaxPathBytes: longer paths are not recorded.
const MaxPathBytes = 1024

// Patch header lines that name a file the patch changes.
var patchFileHeaders = []string{"*** Update File: ", "*** Add File: ", "*** Delete File: ", "*** Move to: "}

// PatchFiles lists the files an apply_patch patch changes, made absolute
// against cwd, each once.
func PatchFiles(patch, cwd string) []string {
	var files []string
	seen := map[string]bool{}
	for _, line := range strings.Split(patch, "\n") {
		for _, h := range patchFileHeaders {
			if !strings.HasPrefix(line, h) {
				continue
			}
			p := strings.TrimSpace(strings.TrimPrefix(line, h))
			if p != "" && !filepath.IsAbs(p) && cwd != "" {
				p = filepath.Join(cwd, p)
			}
			if p != "" && len(p) <= MaxPathBytes && !seen[p] {
				seen[p] = true
				files = append(files, p)
			}
		}
	}
	return files
}
