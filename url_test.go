package main

import (
	"strings"
	"testing"
)

// --- remoteWebURL ---

func TestRemoteWebURL(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		// scp-like shorthand
		{"git@github.com:user/repo.git", "https://github.com/user/repo"},
		{"git@gitlab.com:group/sub/repo.git", "https://gitlab.com/group/sub/repo"},
		{"git@bitbucket.org:user/repo.git", "https://bitbucket.org/user/repo"},
		{"alice@host.example:o/r.git", "https://host.example/o/r"},
		{"host.example:o/r.git", "https://host.example/o/r"},
		// ssh:// and git:// schemes, the SSH port is not the web port
		{"ssh://git@github.com/user/repo.git", "https://github.com/user/repo"},
		{"ssh://git@gitlab.example:2222/acme/demo.git", "https://gitlab.example/acme/demo"},
		{"git+ssh://git@github.com/user/repo.git", "https://github.com/user/repo"},
		{"git://github.com/user/repo.git", "https://github.com/user/repo"},
		// http(s): passthrough, credentials dropped, web port kept
		{"https://github.com/user/repo", "https://github.com/user/repo"},
		{"https://github.com/user/repo.git", "https://github.com/user/repo"},
		{"https://github.com/user/repo/", "https://github.com/user/repo"},
		{"https://user:s3cret@github.com/o/r.git", "https://github.com/o/r"},
		{"https://git.example.com:8443/user/repo.git", "https://git.example.com:8443/user/repo"},
		{"http://git.internal/user/repo.git", "http://git.internal/user/repo"},
		// Azure DevOps
		{"https://org@dev.azure.com/org/proj/_git/repo", "https://dev.azure.com/org/proj/_git/repo"},
		{"git@ssh.dev.azure.com:v3/org/proj/repo", "https://dev.azure.com/org/proj/_git/repo"},
		{"org@vs-ssh.visualstudio.com:v3/org/proj/repo", "https://org.visualstudio.com/proj/_git/repo"},
		// AWS CodeCommit
		{"https://git-codecommit.eu-west-1.amazonaws.com/v1/repos/demo", "https://eu-west-1.console.aws.amazon.com/codesuite/codecommit/repositories/demo"},
		{"ssh://git-codecommit.us-east-1.amazonaws.com/v1/repos/demo", "https://us-east-1.console.aws.amazon.com/codesuite/codecommit/repositories/demo"},
		{"codecommit::eu-west-3://profile@demo", "https://eu-west-3.console.aws.amazon.com/codesuite/codecommit/repositories/demo"},
		// IPv6 hosts keep their brackets, the SSH port still goes
		{"ssh://git@[2001:db8::1]:2222/acme/demo.git", "https://[2001:db8::1]/acme/demo"},
		{"git@[2001:db8::1]:acme/demo.git", "https://[2001:db8::1]/acme/demo"},
		{"[2001:db8::1]:acme/demo.git", "https://[2001:db8::1]/acme/demo"},
		{"[git.example:2222]:acme/demo.git", "https://git.example/acme/demo"},
		{"https://[2001:db8::1]:8443/acme/demo.git", "https://[2001:db8::1]:8443/acme/demo"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := remoteWebURL(tt.input)
			if err != nil {
				t.Fatalf("remoteWebURL(%q) error = %v", tt.input, err)
			}
			if got != tt.want {
				t.Errorf("remoteWebURL(%q)\n  got  %q\n  want %q", tt.input, got, tt.want)
			}
		})
	}
}

// Anything that names no web host would reach the OS opener as a file or a
// flag, so it must be refused rather than passed through.
func TestRemoteWebURLRefusesNonWebRemotes(t *testing.T) {
	for _, remote := range []string{
		"/srv/git/repo.git",
		"../sibling",
		"file:///srv/git/repo.git",
		`C:\repos\demo`,
		"-a Calculator",
		"origin",
		"codecommit://demo",
		"ftp://host.example/repo.git",
	} {
		t.Run(remote, func(t *testing.T) {
			if got, err := remoteWebURL(remote); err == nil {
				t.Errorf("remoteWebURL(%q) = %q, want an error", remote, got)
			}
		})
	}
}

// The error must not echo the remote: a parse failure happens before the
// userinfo could be stripped, so the token would reach the terminal.
func TestRemoteWebURLErrorHidesCredentials(t *testing.T) {
	_, err := remoteWebURL("https://user:tok3n@host.example:abc/o/r.git")
	if err == nil {
		t.Fatal("want an error for an invalid port")
	}
	if strings.Contains(err.Error(), "tok3n") {
		t.Errorf("error leaks the credentials: %v", err)
	}
}

// --- detectProvider ---

func TestDetectProviderReadsTheHost(t *testing.T) {
	tests := []struct {
		name, baseURL, want string
	}{
		{"repo named after another forge", "https://bitbucket.org/team/gitlab-ci", "https://bitbucket.org/team/gitlab-ci/src/main"},
		{"path naming github on a gitlab host", "https://gitlab.example/acme/github.com", "https://gitlab.example/acme/github.com/-/tree/main"},
		{"self-hosted gitlab host", "https://gitlab.corp.example/acme/demo", "https://gitlab.corp.example/acme/demo/-/tree/main"},
		{"gitlab served under /gitlab", "https://git.corp.example/gitlab/acme/demo", "https://git.corp.example/gitlab/acme/demo/-/tree/main"},
		{"org named gitlab on an unknown host", "https://git.corp.example/acme/gitlab", "https://git.corp.example/acme/gitlab/tree/main"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildWebURL(repoContext{baseURL: tt.baseURL, branch: "main"}, "", "")
			if got != tt.want {
				t.Errorf("buildWebURL()\n  got  %q\n  want %q", got, tt.want)
			}
		})
	}
}

// --- pathJoin ---

func TestPathJoin(t *testing.T) {
	tests := []struct {
		parts []string
		want  string
	}{
		{[]string{"https://github.com/u/r", "tree", "main", ""}, "https://github.com/u/r/tree/main"},
		{[]string{"base", "", "middle", ""}, "base/middle"},
		{[]string{"a", "b", "c"}, "a/b/c"},
		{[]string{"a"}, "a"},
		{[]string{""}, ""},
		{[]string{"", ""}, ""},
	}

	for _, tt := range tests {
		got := pathJoin(tt.parts...)
		if got != tt.want {
			t.Errorf("pathJoin(%v) = %q, want %q", tt.parts, got, tt.want)
		}
	}
}

// --- Line anchors ---

func TestAnchorLN(t *testing.T) {
	tests := []struct{ start, end, want string }{
		{"", "", ""},
		{"42", "", "#L42"},
		{"42", "50", "#L42-L50"},
	}
	for _, tt := range tests {
		if got := anchorLN(tt.start, tt.end); got != tt.want {
			t.Errorf("anchorLN(%q, %q) = %q, want %q", tt.start, tt.end, got, tt.want)
		}
	}
}

func TestAnchorGL(t *testing.T) {
	tests := []struct{ start, end, want string }{
		{"", "", ""},
		{"42", "", "#L42"},
		{"42", "50", "#L42-50"}, // GitLab: no second "L"
	}
	for _, tt := range tests {
		if got := anchorGL(tt.start, tt.end); got != tt.want {
			t.Errorf("anchorGL(%q, %q) = %q, want %q", tt.start, tt.end, got, tt.want)
		}
	}
}

func TestAnchorBB(t *testing.T) {
	tests := []struct{ start, end, want string }{
		{"", "", ""},
		{"42", "", "#lines-42"},
		{"42", "50", "#lines-42:50"},
	}
	for _, tt := range tests {
		if got := anchorBB(tt.start, tt.end); got != tt.want {
			t.Errorf("anchorBB(%q, %q) = %q, want %q", tt.start, tt.end, got, tt.want)
		}
	}
}

func TestAnchorADO(t *testing.T) {
	tests := []struct{ start, end, want string }{
		{"", "", ""},
		{"42", "", "&line=42&lineEnd=42&lineStartColumn=1&lineEndColumn=1"},
		{"42", "50", "&line=42&lineEnd=50&lineStartColumn=1&lineEndColumn=1"},
	}
	for _, tt := range tests {
		if got := anchorADO(tt.start, tt.end); got != tt.want {
			t.Errorf("anchorADO(%q, %q) = %q, want %q", tt.start, tt.end, got, tt.want)
		}
	}
}

// --- buildWebURL ---

func TestBuildWebURL(t *testing.T) {
	tests := []struct {
		name       string
		ctx        repoContext
		lineNumber string
		commitHash string
		want       string
	}{
		// GitHub
		{
			name: "github/root",
			ctx:  repoContext{baseURL: "https://github.com/user/repo", branch: "main"},
			want: "https://github.com/user/repo/tree/main",
		},
		{
			name: "github/file",
			ctx:  repoContext{baseURL: "https://github.com/user/repo", branch: "main", relPath: "main.go"},
			want: "https://github.com/user/repo/tree/main/main.go",
		},
		{
			name:       "github/file+line",
			ctx:        repoContext{baseURL: "https://github.com/user/repo", branch: "main", relPath: "main.go"},
			lineNumber: "42",
			want:       "https://github.com/user/repo/tree/main/main.go#L42",
		},
		{
			name:       "github/file+range",
			ctx:        repoContext{baseURL: "https://github.com/user/repo", branch: "main", relPath: "main.go"},
			lineNumber: "42-50",
			want:       "https://github.com/user/repo/tree/main/main.go#L42-L50",
		},
		{
			name:       "github/commit-page",
			ctx:        repoContext{baseURL: "https://github.com/user/repo", branch: "main"},
			commitHash: "abc1234",
			want:       "https://github.com/user/repo/commit/abc1234",
		},
		{
			name:       "github/file-at-commit",
			ctx:        repoContext{baseURL: "https://github.com/user/repo", branch: "main", relPath: "main.go"},
			commitHash: "abc1234",
			want:       "https://github.com/user/repo/blob/abc1234/main.go",
		},
		{
			name:       "github/file-at-commit+line",
			ctx:        repoContext{baseURL: "https://github.com/user/repo", branch: "main", relPath: "main.go"},
			commitHash: "abc1234",
			lineNumber: "10",
			want:       "https://github.com/user/repo/blob/abc1234/main.go#L10",
		},

		// GitLab
		{
			name: "gitlab/root",
			ctx:  repoContext{baseURL: "https://gitlab.com/user/repo", branch: "main"},
			want: "https://gitlab.com/user/repo/-/tree/main",
		},
		{
			name: "gitlab/file",
			ctx:  repoContext{baseURL: "https://gitlab.com/user/repo", branch: "main", relPath: "main.go"},
			want: "https://gitlab.com/user/repo/-/tree/main/main.go",
		},
		{
			name:       "gitlab/file+range",
			ctx:        repoContext{baseURL: "https://gitlab.com/user/repo", branch: "main", relPath: "main.go"},
			lineNumber: "42-50",
			want:       "https://gitlab.com/user/repo/-/tree/main/main.go#L42-50",
		},
		{
			name:       "gitlab/commit-page",
			ctx:        repoContext{baseURL: "https://gitlab.com/user/repo", branch: "main"},
			commitHash: "abc1234",
			want:       "https://gitlab.com/user/repo/-/commit/abc1234",
		},
		{
			name:       "gitlab/file-at-commit",
			ctx:        repoContext{baseURL: "https://gitlab.com/user/repo", branch: "main", relPath: "main.go"},
			commitHash: "abc1234",
			want:       "https://gitlab.com/user/repo/-/blob/abc1234/main.go",
		},
		// Self-hosted GitLab (contains "gitlab" but not "gitlab.com")
		{
			name: "gitlab/self-hosted",
			ctx:  repoContext{baseURL: "https://git.mycompany.com/gitlab/user/repo", branch: "feat"},
			want: "https://git.mycompany.com/gitlab/user/repo/-/tree/feat",
		},

		// Bitbucket
		{
			name: "bitbucket/root",
			ctx:  repoContext{baseURL: "https://bitbucket.org/user/repo", branch: "main"},
			want: "https://bitbucket.org/user/repo/src/main",
		},
		{
			name: "bitbucket/file",
			ctx:  repoContext{baseURL: "https://bitbucket.org/user/repo", branch: "main", relPath: "main.go"},
			want: "https://bitbucket.org/user/repo/src/main/main.go",
		},
		{
			name:       "bitbucket/file+line",
			ctx:        repoContext{baseURL: "https://bitbucket.org/user/repo", branch: "main", relPath: "main.go"},
			lineNumber: "42",
			want:       "https://bitbucket.org/user/repo/src/main/main.go#lines-42",
		},
		{
			name:       "bitbucket/file+range",
			ctx:        repoContext{baseURL: "https://bitbucket.org/user/repo", branch: "main", relPath: "main.go"},
			lineNumber: "42-50",
			want:       "https://bitbucket.org/user/repo/src/main/main.go#lines-42:50",
		},
		{
			name:       "bitbucket/commit-page",
			ctx:        repoContext{baseURL: "https://bitbucket.org/user/repo", branch: "main"},
			commitHash: "abc1234",
			want:       "https://bitbucket.org/user/repo/commits/abc1234",
		},
		{
			name:       "bitbucket/file-at-commit",
			ctx:        repoContext{baseURL: "https://bitbucket.org/user/repo", branch: "main", relPath: "main.go"},
			commitHash: "abc1234",
			want:       "https://bitbucket.org/user/repo/src/abc1234/main.go",
		},

		// Azure DevOps
		{
			name: "azure/root",
			ctx:  repoContext{baseURL: "https://dev.azure.com/org/proj/_git/repo", branch: "main"},
			want: "https://dev.azure.com/org/proj/_git/repo?version=GBmain",
		},
		{
			name: "azure/file",
			ctx:  repoContext{baseURL: "https://dev.azure.com/org/proj/_git/repo", branch: "main", relPath: "main.go"},
			want: "https://dev.azure.com/org/proj/_git/repo?version=GBmain&path=/main.go",
		},
		{
			name:       "azure/file+line",
			ctx:        repoContext{baseURL: "https://dev.azure.com/org/proj/_git/repo", branch: "main", relPath: "main.go"},
			lineNumber: "42",
			want:       "https://dev.azure.com/org/proj/_git/repo?version=GBmain&path=/main.go&line=42&lineEnd=42&lineStartColumn=1&lineEndColumn=1",
		},
		{
			name:       "azure/file+range",
			ctx:        repoContext{baseURL: "https://dev.azure.com/org/proj/_git/repo", branch: "main", relPath: "main.go"},
			lineNumber: "42-50",
			want:       "https://dev.azure.com/org/proj/_git/repo?version=GBmain&path=/main.go&line=42&lineEnd=50&lineStartColumn=1&lineEndColumn=1",
		},
		{
			name:       "azure/commit-page",
			ctx:        repoContext{baseURL: "https://dev.azure.com/org/proj/_git/repo", branch: "main"},
			commitHash: "abc1234",
			want:       "https://dev.azure.com/org/proj/_git/repo/commit/abc1234",
		},
		{
			name:       "azure/file-at-commit",
			ctx:        repoContext{baseURL: "https://dev.azure.com/org/proj/_git/repo", branch: "main", relPath: "main.go"},
			commitHash: "abc1234",
			want:       "https://dev.azure.com/org/proj/_git/repo?version=GCabc1234&path=/main.go",
		},

		// Gitea
		{
			name: "gitea/root",
			ctx:  repoContext{baseURL: "https://gitea.example.com/user/repo", branch: "main"},
			want: "https://gitea.example.com/user/repo/src/branch/main",
		},
		{
			name: "gitea/file",
			ctx:  repoContext{baseURL: "https://gitea.example.com/user/repo", branch: "main", relPath: "main.go"},
			want: "https://gitea.example.com/user/repo/src/branch/main/main.go",
		},
		{
			name:       "gitea/commit-page",
			ctx:        repoContext{baseURL: "https://gitea.example.com/user/repo", branch: "main"},
			commitHash: "abc1234",
			want:       "https://gitea.example.com/user/repo/commit/abc1234",
		},
		{
			name:       "gitea/file-at-commit",
			ctx:        repoContext{baseURL: "https://gitea.example.com/user/repo", branch: "main", relPath: "main.go"},
			commitHash: "abc1234",
			want:       "https://gitea.example.com/user/repo/src/commit/abc1234/main.go",
		},

		// Gogs
		{
			name: "gogs/root",
			ctx:  repoContext{baseURL: "https://gogs.example.com/user/repo", branch: "main"},
			want: "https://gogs.example.com/user/repo/src/main",
		},
		{
			name:       "gogs/commit-page",
			ctx:        repoContext{baseURL: "https://gogs.example.com/user/repo", branch: "main"},
			commitHash: "abc1234",
			want:       "https://gogs.example.com/user/repo/commit/abc1234",
		},

		// AWS CodeCommit
		{
			name: "codecommit/root",
			ctx:  repoContext{baseURL: "https://console.aws.amazon.com/codesuite/codecommit/repositories/repo", branch: "main"},
			want: "https://console.aws.amazon.com/codesuite/codecommit/repositories/repo/browse/refs/heads/main/--/",
		},
		{
			name: "codecommit/file",
			ctx:  repoContext{baseURL: "https://console.aws.amazon.com/codesuite/codecommit/repositories/repo", branch: "main", relPath: "main.go"},
			want: "https://console.aws.amazon.com/codesuite/codecommit/repositories/repo/browse/refs/heads/main/--/main.go",
		},
		{
			name:       "codecommit/commit-page",
			ctx:        repoContext{baseURL: "https://console.aws.amazon.com/codesuite/codecommit/repositories/repo", branch: "main"},
			commitHash: "abc1234",
			want:       "https://console.aws.amazon.com/codesuite/codecommit/repositories/repo/commit/abc1234",
		},
		{
			name:       "codecommit/line-ignored",
			ctx:        repoContext{baseURL: "https://console.aws.amazon.com/codesuite/codecommit/repositories/repo", branch: "main", relPath: "main.go"},
			lineNumber: "42",
			want:       "https://console.aws.amazon.com/codesuite/codecommit/repositories/repo/browse/refs/heads/main/--/main.go",
		},

		// Detached HEAD: the tree at the checked-out commit, not the default branch
		{
			name: "detached/github file",
			ctx:  repoContext{baseURL: "https://github.com/user/repo", commit: "abc1234", relPath: "main.go"},
			want: "https://github.com/user/repo/tree/abc1234/main.go",
		},
		{
			name: "detached/gitea",
			ctx:  repoContext{baseURL: "https://gitea.example.com/user/repo", commit: "abc1234"},
			want: "https://gitea.example.com/user/repo/src/commit/abc1234",
		},
		{
			name: "detached/azure file",
			ctx:  repoContext{baseURL: "https://dev.azure.com/org/proj/_git/repo", commit: "abc1234", relPath: "main.go"},
			want: "https://dev.azure.com/org/proj/_git/repo?version=GCabc1234&path=/main.go",
		},
		{
			name: "detached/codecommit root",
			ctx:  repoContext{baseURL: "https://console.aws.amazon.com/codesuite/codecommit/repositories/repo", commit: "abc1234"},
			want: "https://console.aws.amazon.com/codesuite/codecommit/repositories/repo/browse/abc1234/--/",
		},
		{
			name:       "detached/explicit --commit wins",
			ctx:        repoContext{baseURL: "https://github.com/user/repo", commit: "abc1234"},
			commitHash: "def5678",
			want:       "https://github.com/user/repo/commit/def5678",
		},

		// Default fallback
		{
			name: "default/root",
			ctx:  repoContext{baseURL: "https://custom.git.host/user/repo", branch: "main"},
			want: "https://custom.git.host/user/repo/tree/main",
		},
		{
			name:       "default/commit-page",
			ctx:        repoContext{baseURL: "https://custom.git.host/user/repo", branch: "main"},
			commitHash: "abc1234",
			want:       "https://custom.git.host/user/repo/commit/abc1234",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildWebURL(tt.ctx, tt.lineNumber, tt.commitHash)
			if got != tt.want {
				t.Errorf("buildWebURL()\n  got  %q\n  want %q", got, tt.want)
			}
		})
	}
}

// A branch name or a file path accepts characters that git allows but a URL or
// a command interpreter does not. Every one of these must leave buildWebURL
// percent-encoded, and the slashes that structure the URL must survive.
func TestBuildWebURLEscaping(t *testing.T) {
	tests := []struct {
		name       string
		ctx        repoContext
		lineNumber string
		commitHash string
		want       string
	}{
		{
			name: "ampersand in branch is encoded",
			ctx:  repoContext{baseURL: "https://github.com/user/repo", branch: "main&calc"},
			want: "https://github.com/user/repo/tree/main%26calc",
		},
		{
			name: "pipe in branch is encoded",
			ctx:  repoContext{baseURL: "https://github.com/user/repo", branch: "main|calc"},
			want: "https://github.com/user/repo/tree/main%7Ccalc",
		},
		{
			name: "fragment in branch is encoded",
			ctx:  repoContext{baseURL: "https://github.com/user/repo", branch: "main#frag"},
			want: "https://github.com/user/repo/tree/main%23frag",
		},
		{
			name: "slashes in a ref stay separators",
			ctx:  repoContext{baseURL: "https://github.com/user/repo", branch: "feat/nested/x"},
			want: "https://github.com/user/repo/tree/feat/nested/x",
		},
		{
			name: "space and ampersand in a path are encoded",
			ctx:  repoContext{baseURL: "https://github.com/user/repo", branch: "main", relPath: "dir a/f&g.go"},
			want: "https://github.com/user/repo/tree/main/dir%20a/f%26g.go",
		},
		{
			name: "baseURL scheme and host are left alone",
			ctx:  repoContext{baseURL: "https://git.example.com:8443/user/repo", branch: "main"},
			want: "https://git.example.com:8443/user/repo/tree/main",
		},
		{
			name:       "commit hash is encoded",
			ctx:        repoContext{baseURL: "https://github.com/user/repo", branch: "main"},
			commitHash: "abc123&calc",
			want:       "https://github.com/user/repo/commit/abc123%26calc",
		},
		{
			name:       "line number is encoded",
			ctx:        repoContext{baseURL: "https://github.com/user/repo", branch: "main", relPath: "main.go"},
			lineNumber: "42&calc",
			want:       "https://github.com/user/repo/tree/main/main.go#L42%26calc",
		},
		{
			name: "gitlab ref is encoded",
			ctx:  repoContext{baseURL: "https://gitlab.com/user/repo", branch: "main&calc"},
			want: "https://gitlab.com/user/repo/-/tree/main%26calc",
		},
		{
			name: "azure devops query ref is encoded",
			ctx:  repoContext{baseURL: "https://dev.azure.com/org/proj/_git/repo", branch: "main&calc"},
			want: "https://dev.azure.com/org/proj/_git/repo?version=GBmain%26calc",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := buildWebURL(tt.ctx, tt.lineNumber, tt.commitHash); got != tt.want {
				t.Errorf("buildWebURL()\n  got  %q\n  want %q", got, tt.want)
			}
		})
	}
}
