// Turns "src/app.tsx" or "database migration" into the key a claim is
// stored under. Files are keyed by repository + path inside it, so every
// worktree of one repository points at the same key.
package bridge

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

var caseInsensitive = runtime.GOOS == "windows" || runtime.GOOS == "darwin"

func normPath(p string) string {
	s := strings.ReplaceAll(p, `\`, "/")
	if caseInsensitive {
		return strings.ToLower(s)
	}
	return s
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// Repo: Root is the checkout that holds the path; Main is the repository's
// main folder (the same as Root unless Root is a git worktree).
type Repo struct{ Root, Main string }

var reGitdir = regexp.MustCompile(`(?m)^gitdir:\s*(.+?)\s*$`)

func resolvePath(base, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	if runtime.GOOS == "windows" && (strings.HasPrefix(p, `\`) || strings.HasPrefix(p, "/")) {
		return filepath.Clean(filepath.VolumeName(base) + p)
	}
	return filepath.Join(base, p)
}

func FindRepo(start string) *Repo {
	dir := start
	if !isDir(start) {
		dir = filepath.Dir(start)
	}
	for {
		dotgit := filepath.Join(dir, ".git")
		if st, err := os.Stat(dotgit); err == nil {
			if st.IsDir() {
				return &Repo{Root: dir, Main: dir}
			}
			data, err := os.ReadFile(dotgit)
			m := reGitdir.FindStringSubmatch(string(data))
			if err != nil || m == nil {
				return &Repo{Root: dir, Main: dir}
			}
			gitdir := resolvePath(dir, m[1])
			common := gitdir
			if c, err := os.ReadFile(filepath.Join(gitdir, "commondir")); err == nil {
				common = resolvePath(gitdir, strings.TrimSpace(string(c)))
			}
			main := dir
			if strings.ToLower(filepath.Base(common)) == ".git" {
				main = filepath.Dir(common)
			}
			return &Repo{Root: dir, Main: main}
		}
		up := filepath.Dir(dir)
		if up == dir {
			return nil
		}
		dir = up
	}
}

var reShellPath = regexp.MustCompile(`(?i)^/([a-z])(/.*)?$`)

// fromShellPath turns Git Bash style "/c/Users/..." into "C:/Users/..." on Windows.
func fromShellPath(p string) string {
	if runtime.GOOS == "windows" {
		if m := reShellPath.FindStringSubmatch(p); m != nil {
			rest := m[2]
			if rest == "" {
				rest = "/"
			}
			return strings.ToUpper(m[1]) + ":" + rest
		}
	}
	return p
}

// realPath follows the links in the part of a path that exists (a project
// moved to another drive leaves a junction in its place); the rest is kept.
func realPath(p string) string {
	if !filepath.IsAbs(p) {
		return p
	}
	rest := ""
	for dir := p; ; {
		if real, ok := finalPath(dir); ok {
			return filepath.Join(real, rest)
		}
		up := filepath.Dir(dir)
		if up == dir {
			return p
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = up
	}
}

func asWritten(p string) string { return p }

func PathResource(input, cwd string) (Resource, error) {
	raw := fromShellPath(jsTrim(input))
	if raw == "" {
		return Resource{}, errors.New("empty path")
	}
	abs := resolvePath(cwd, raw)
	dir := strings.HasSuffix(raw, "/") || strings.HasSuffix(raw, `\`) || isDir(abs)
	// One file reached through two paths (a junction and the folder it points
	// to) gets one key. Older versions keyed the path as written: Alias.
	res := pathResource(abs, dir, realPath)
	if written := pathResource(abs, dir, asWritten); written.Resource != res.Resource {
		res.Alias = written.Resource
	}
	return res, nil
}

func pathResource(abs string, dir bool, follow func(string) string) Resource {
	abs = follow(abs)
	var key, shown string
	if repo := FindRepo(abs); repo != nil {
		// The same file in any worktree gets the key of its copy in the main folder.
		rel, err := filepath.Rel(repo.Root, abs)
		if err != nil || rel == "." {
			rel = ""
		}
		repo.Main = follow(repo.Main)
		key = "path:" + normPath(filepath.Join(repo.Main, rel))
		var parts []string
		for _, p := range []string{strings.TrimRight(folderName(repo.Main), `\/`), strings.ReplaceAll(rel, `\`, "/")} {
			if p != "" {
				parts = append(parts, p)
			}
		}
		shown = strings.Join(parts, "/")
	} else {
		key = "path:" + normPath(abs)
		shown = strings.ReplaceAll(abs, `\`, "/")
	}
	kind := "file"
	if dir {
		kind = "folder"
		if !strings.HasSuffix(key, "/") {
			key += "/"
		}
		if !strings.HasSuffix(shown, "/") {
			shown += "/"
		}
	}
	return Resource{Resource: key, Label: shown, Kind: kind}
}

var reTrailingSlashes = regexp.MustCompile(`[\\/]+$`)

func TaskResource(text string) (Resource, error) {
	t := collapseWS(jsTrim(text))
	if t == "" {
		return Resource{}, errors.New("empty task")
	}
	return Resource{Resource: "task:" + reTrailingSlashes.ReplaceAllString(strings.ToLower(t), ""), Label: t, Kind: "task"}, nil
}
