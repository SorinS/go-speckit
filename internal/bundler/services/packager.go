// This file ports packager.py: produce a single versioned distributable
// artifact from a bundle dir.
//
// `specify bundle build` zips the manifest, README, and any local assets into
// <id>-<version>.zip. Build refuses on an invalid manifest, pointing the author
// to `validate`. All file reads are confined within the bundle source directory
// (Principle V path confinement).
package services

import (
	"archive/zip"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	bundler "github.com/sorins/go-speckit/internal/bundler"
	lib "github.com/sorins/go-speckit/internal/bundler/lib"
	"github.com/sorins/go-speckit/internal/bundler/models"
)

// excludeNames mirrors EXCLUDE_NAMES: files/dirs never included in an artifact.
var excludeNames = map[string]struct{}{
	".git":        {},
	"__pycache__": {},
	".DS_Store":   {},
}

// fixedTimestamp mirrors _FIXED_TIMESTAMP: fixed member timestamp (zip epoch)
// for reproducible, byte-stable artifacts.
var fixedTimestamp = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)

// BuildResult mirrors the BuildResult dataclass.
type BuildResult struct {
	ArtifactPath string
	FileCount    int
}

// BuildBundle mirrors build_bundle. Pass outputDir "" for None (artifact written
// alongside the manifest).
func BuildBundle(bundleDir string, outputDir string) (*BuildResult, error) {
	bundleDir, err := filepath.Abs(bundleDir)
	if err != nil {
		return nil, err
	}
	bundleDir = resolvePath(bundleDir)

	manifestPath := filepath.Join(bundleDir, "bundle.yml")
	if !auxExists(manifestPath) {
		return nil, bundler.NewError(fmt.Sprintf("No bundle.yml found in '%s'.", bundleDir))
	}

	// The artifact contract requires a human-facing README.md alongside the
	// manifest; refuse early rather than publish a bundle with no description.
	if !auxExists(filepath.Join(bundleDir, "README.md")) {
		return nil, bundler.NewError(fmt.Sprintf(
			"No README.md found in '%s'. Every bundle must ship a README.md describing it.",
			bundleDir))
	}

	manifest, err := models.BundleManifestFromFile(manifestPath)
	if err != nil {
		return nil, err
	}
	report := ValidateManifest(manifest, nil)
	if !report.OK() {
		return nil, bundler.NewError(
			"Refusing to build an invalid manifest. Run 'specify bundle validate' and fix:\n  - " +
				strings.Join(report.Errors, "\n  - "))
	}

	outDir := bundleDir
	if outputDir != "" {
		abs, err := filepath.Abs(outputDir)
		if err != nil {
			return nil, err
		}
		outDir = resolvePath(abs)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	artifactName := fmt.Sprintf("%s-%s.zip", manifest.Bundle.ID, manifest.Bundle.Version)
	artifactPath := filepath.Join(outDir, artifactName)
	// Defense in depth: even though ValidateManifest rejects unsafe ids, make sure
	// a crafted id cannot push the artifact outside the output directory.
	if _, err := lib.EnsureWithin(outDir, artifactPath); err != nil {
		return nil, err
	}

	// If the output dir lives inside the bundle, skip its whole subtree so
	// previously-built artifacts are never re-packaged.
	skipDir := ""
	if outDir != bundleDir && isWithin(bundleDir, outDir) {
		skipDir = outDir
	}
	// Also skip any prior build artifact for this bundle. Match only a
	// semver-looking version segment so legitimate assets that merely start with
	// the bundle id (e.g. <id>-assets.zip) are still packaged.
	artifactRE := regexp.MustCompile(
		"^" + regexp.QuoteMeta(manifest.Bundle.ID) + `-\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?\.zip$`)

	files, err := collectFiles(bundleDir, artifactPath, skipDir, artifactRE)
	if err != nil {
		return nil, err
	}

	out, err := os.Create(artifactPath)
	if err != nil {
		return nil, bundler.NewError(fmt.Sprintf("Could not write %s: %s", artifactPath, err))
	}
	archive := zip.NewWriter(out)
	for _, filePath := range files {
		// Confinement: every packaged file must live under bundle_dir.
		if _, err := lib.EnsureWithin(bundleDir, filePath); err != nil {
			archive.Close()
			out.Close()
			return nil, err
		}
		rel, err := filepath.Rel(bundleDir, filePath)
		if err != nil {
			archive.Close()
			out.Close()
			return nil, err
		}
		arcname := filepath.ToSlash(rel)
		info, err := os.Stat(filePath)
		if err != nil {
			archive.Close()
			out.Close()
			return nil, err
		}
		// Reproducible, normalized permissions: 0755 when any execute bit is set
		// on the source, otherwise 0644.
		var mode os.FileMode = 0o644
		if info.Mode().Perm()&0o111 != 0 {
			mode = 0o755
		}
		header := &zip.FileHeader{Name: arcname, Method: zip.Deflate}
		header.Modified = fixedTimestamp
		header.ExternalAttrs = uint32(mode) << 16
		w, err := archive.CreateHeader(header)
		if err != nil {
			archive.Close()
			out.Close()
			return nil, err
		}
		content, err := os.ReadFile(filePath)
		if err != nil {
			archive.Close()
			out.Close()
			return nil, err
		}
		if _, err := w.Write(content); err != nil {
			archive.Close()
			out.Close()
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		out.Close()
		return nil, err
	}
	if err := out.Close(); err != nil {
		return nil, err
	}

	return &BuildResult{ArtifactPath: artifactPath, FileCount: len(files)}, nil
}

// resolvePath mirrors Path.resolve(): follow symlinks to an absolute canonical
// path, falling back to the input on error (matching resolve(strict=False)).
func resolvePath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return p
}

// isWithin mirrors _is_within: whether child is under parent.
func isWithin(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// collectFiles mirrors _collect_files: walk bundleDir (never descending into
// symlinked dirs), pruning excluded names and any prior build artifact, and
// return the sorted list of packaged files.
func collectFiles(bundleDir, skip, skipDir string, artifactRE *regexp.Regexp) ([]string, error) {
	var collected []string
	err := filepath.WalkDir(bundleDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == bundleDir {
				return nil
			}
			name := d.Name()
			// Prune excluded directories and symlinked directories.
			if _, excluded := excludeNames[name]; excluded {
				return filepath.SkipDir
			}
			if isSymlink(path) {
				return filepath.SkipDir
			}
			// Prune the output subtree living inside the bundle.
			if skipDir != "" && isWithin(skipDir, path) {
				return filepath.SkipDir
			}
			return nil
		}
		// Regular file (or symlink to one).
		name := d.Name()
		if path == skip {
			return nil
		}
		if _, excluded := excludeNames[name]; excluded {
			return nil
		}
		if artifactRE != nil && artifactRE.MatchString(name) {
			return nil
		}
		if isSymlink(path) {
			return nil
		}
		collected = append(collected, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(collected)
	return collected, nil
}

// isSymlink reports whether path is a symbolic link (Path.is_symlink()).
func isSymlink(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeSymlink != 0
}
