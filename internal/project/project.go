// Package project finds the repository a folder belongs to and names it in a
// way that survives a moved checkout, so a project's drafts follow it across
// clones and machines.
package project

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Dir is one project: its root, the folder name shown in the app, and an
// identity that stays the same when the checkout moves.
type Dir struct {
	Root string
	Name string
	// ID is the origin URL when the repository has one, and the absolute root
	// otherwise. Two checkouts of one repository share an ID; two unrelated
	// folders that happen to have the same name do not.
	ID string
}

// Find locates the repository root that holds dir. A folder outside any
// repository is its own project: a plain folder of notes still deserves a
// document, and refusing it would make the app's rules depend on git.
func Find(dir string) (Dir, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return Dir{}, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return Dir{}, err
	}
	if !info.IsDir() {
		return Dir{}, errors.New("不是一个文件夹")
	}
	root := Root(abs)
	name := filepath.Base(root)
	if name == "" || name == string(filepath.Separator) {
		name = root
	}
	return Dir{Root: root, Name: name, ID: ID(root)}, nil
}

// Root walks up from dir to the repository root. A folder with no repository
// above it is its own root.
func Root(dir string) string {
	for at := dir; ; {
		if _, err := os.Stat(filepath.Join(at, ".git")); err == nil {
			return at
		}
		parent := filepath.Dir(at)
		if parent == at {
			return dir
		}
		at = parent
	}
}

// ID names a project by its origin URL, so a clone in another folder keeps the
// same drafts, rewrites and backups. A repository without an origin falls back
// to the path, which is stable for as long as the checkout stays put.
func ID(root string) string {
	source := remoteURL(root)
	if source == "" {
		source = "path:" + root
	}
	sum := sha256.Sum256([]byte(NormalizeRemote(source)))
	return hex.EncodeToString(sum[:])[:16]
}

// NormalizeRemote reduces the ways one repository is written to a single
// string: scp-style SSH, ssh://, https://, with or without .git.
func NormalizeRemote(url string) string {
	s := strings.TrimSpace(url)
	if s == "" {
		return ""
	}
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	// Strip credentials and the host's port is kept: hosts serve the same path.
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	s = strings.Replace(s, ":", "/", 1)
	s = strings.TrimSuffix(s, "/")
	s = strings.TrimSuffix(s, ".git")
	return strings.ToLower(s)
}

// remoteURL reads the origin URL out of the repository's config without
// starting git: one small file, read while the user waits.
func remoteURL(root string) string {
	gitPath := filepath.Join(root, ".git")
	configPath := filepath.Join(gitPath, "config")
	if info, err := os.Stat(gitPath); err == nil && !info.IsDir() {
		// A worktree or submodule: .git is a file pointing at the real one.
		data, err := os.ReadFile(gitPath)
		if err != nil {
			return ""
		}
		dir := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(data)), "gitdir:"))
		if dir == "" {
			return ""
		}
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(root, dir)
		}
		configPath = filepath.Join(dir, "config")
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		return ""
	}
	return originFromConfig(string(data))
}

func originFromConfig(config string) string {
	inOrigin := false
	for _, line := range strings.Split(config, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			inOrigin = trimmed == `[remote "origin"]`
			continue
		}
		if !inOrigin {
			continue
		}
		key, value, ok := strings.Cut(trimmed, "=")
		if ok && strings.TrimSpace(key) == "url" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
