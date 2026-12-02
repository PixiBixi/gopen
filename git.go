package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// repoContext holds all git information needed to build a web URL.
type repoContext struct {
	baseURL string // HTTPS URL of the remote
	branch  string // empty when HEAD is detached
	commit  string // the commit a detached HEAD sits on; empty on a branch
	relPath string // relative path from repo root; empty = repo root
}

// effectiveCwd returns the working directory, applying GIT_PREFIX when
// gopen is invoked via a git alias (git changes cwd to repo root).
func effectiveCwd() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to get working directory: %w", err)
	}
	if prefix := os.Getenv("GIT_PREFIX"); prefix != "" {
		return filepath.Join(cwd, prefix), nil
	}
	return cwd, nil
}

// resolvePath returns the absolute path to the target file or directory.
func resolvePath(paths []string) (string, error) {
	var p string
	if len(paths) > 0 {
		p = paths[0]
		if !filepath.IsAbs(p) {
			cwd, err := effectiveCwd()
			if err != nil {
				return "", err
			}
			p = filepath.Join(cwd, p)
		}
	} else {
		var err error
		p, err = effectiveCwd()
		if err != nil {
			return "", err
		}
	}

	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("path does not exist: %w", err)
	}
	return p, nil
}

// getRepoContext collects all git information needed to build the web URL.
//
// It prefers reading .git directly, which avoids four subprocess forks, and
// defers to the git binary whenever the fast path cannot be certain of the
// result. Correctness always wins over speed: the fast path must never return
// a value that differs from what git would have produced, so every state it
// does not fully understand is an error here, not a guess.
func getRepoContext(targetPath, remoteName string) (repoContext, error) {
	if ctx, err := readRepoContextFromDisk(targetPath, remoteName); err == nil {
		return ctx, nil
	}
	return repoContextViaGit(targetPath, remoteName)
}

// repoContextViaGit is the subprocess fallback: four git invocations.
func repoContextViaGit(targetPath, remoteName string) (repoContext, error) {
	// Same resolution the fast path applies, from the same helper so the two
	// cannot drift: git reports a symlink-resolved root, so the target has to
	// be expressed in the resolved namespace too or relPath fills with "..".
	// On macOS /var is a symlink to /private/var, which makes this routine.
	dir, resolvedTarget, err := resolveTarget(targetPath)
	if err != nil {
		return repoContext{}, err
	}

	if !isGitRepo(dir) {
		return repoContext{}, errors.New("not in a git repository")
	}

	remoteURL, err := getGitRemoteURL(remoteName, dir)
	if err != nil {
		return repoContext{}, err
	}

	branch, err := getCurrentBranch(dir)
	if err != nil {
		return repoContext{}, err
	}
	var commit string
	if branch == detachedHEAD {
		if commit, err = getHeadCommit(dir); err != nil {
			return repoContext{}, err
		}
		branch = ""
	}

	repoRoot, err := getRepoRoot(dir)
	if err != nil {
		return repoContext{}, err
	}

	relPath, err := relativeToRoot(repoRoot, resolvedTarget)
	if err != nil {
		return repoContext{}, err
	}

	baseURL, err := remoteWebURL(remoteURL)
	if err != nil {
		return repoContext{}, fmt.Errorf("remote %q: %w", remoteName, err)
	}

	return repoContext{
		baseURL: baseURL,
		branch:  branch,
		commit:  commit,
		relPath: relPath,
	}, nil
}

// getHeadCommit returns the commit a detached HEAD sits on: the branch-less
// "HEAD" would open the forge's default branch instead of the checkout.
func getHeadCommit(dir string) (string, error) {
	output, err := gitOutput(dir, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("failed to resolve HEAD: %w", err)
	}
	return output, nil
}

func isGitRepo(dir string) bool {
	cmd := exec.Command("git", "rev-parse", "--git-dir")
	cmd.Dir = dir
	return cmd.Run() == nil
}

func getGitRemoteURL(remoteName, dir string) (string, error) {
	output, err := gitOutput(dir, "remote", "get-url", remoteName)
	if err != nil {
		return "", fmt.Errorf("failed to get remote URL for '%s': %w", remoteName, err)
	}
	return output, nil
}

// getCurrentBranch asks for HEAD's full ref name. --abbrev-ref is not enough:
// it prints "heads/x" when a tag or a remote-tracking ref shares the branch's
// name, which no forge can resolve and which the fast path never produces.
func getCurrentBranch(dir string) (string, error) {
	ref, err := gitOutput(dir, "rev-parse", "--symbolic-full-name", "HEAD")
	if err != nil {
		return "", fmt.Errorf("failed to get current branch: %w", err)
	}

	if ref == detachedHEAD {
		return detachedHEAD, nil
	}
	branch, ok := strings.CutPrefix(ref, headRefPrefix)
	if !ok {
		return "", fmt.Errorf("HEAD points at %q, which is not a branch", ref)
	}
	return branch, nil
}

func getRepoRoot(dir string) (string, error) {
	output, err := gitOutput(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("failed to get repo root: %w", err)
	}
	return output, nil
}

// gitOutput runs git in dir and returns its trimmed stdout. A failure carries
// the first line of git's stderr: "exit status 128" alone says nothing.
func gitOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	output, err := cmd.Output()
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			msg, _, _ := strings.Cut(strings.TrimSpace(string(exitErr.Stderr)), "\n")
			if msg != "" {
				return "", fmt.Errorf("%w: %s", err, msg)
			}
		}
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}
