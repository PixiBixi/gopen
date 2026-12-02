package main

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// provider defines how to build URLs for a specific git hosting platform.
type provider struct {
	// match is tested against the lowercased host only: a repository path such
	// as team/gitlab-ci must not pick the forge.
	match func(host string) bool
	// rootSegment recognises a self-hosted install served under a path prefix
	// (https://git.example.com/gitlab/...), tried only when no host matches.
	rootSegment string
	treeURL     func(base, ref, path string) string
	// treeAtCommitURL browses the tree at a commit, for a detached HEAD. Nil
	// means treeURL already accepts a commit hash in place of a branch.
	treeAtCommitURL func(base, hash, path string) string
	commitURL       func(base, hash, path string) string
	lineAnchor      func(start, end string) string
}

// pathJoin builds a slash-joined URL, skipping empty segments.
func pathJoin(parts ...string) string {
	var segments []string
	for _, p := range parts {
		if p != "" {
			segments = append(segments, p)
		}
	}
	return strings.Join(segments, "/")
}

// escapeURLPath percent-encodes every slash-separated component of p and keeps
// the separators: a ref like "feat/x" and a nested file path both need real
// slashes once they land in the URL.
func escapeURLPath(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = escapeURLSegment(part)
	}
	return strings.Join(parts, "/")
}

// escapeURLSegment percent-encodes one component. url.PathEscape is NOT enough:
// it leaves the sub-delimiters &, $ and = raw, and a raw & from a git-legal
// branch name both truncates the URL and separates commands in
// `cmd /c start <url>` on Windows. Do NOT swap this back to PathEscape.
func escapeURLSegment(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

// Line anchor helpers: return a fragment or query suffix for line highlighting.

func anchorLN(start, end string) string { // GitHub, Gitea, default: #L42 or #L42-L50
	if start == "" {
		return ""
	}
	if end == "" {
		return "#L" + start
	}
	return "#L" + start + "-L" + end
}

func anchorGL(start, end string) string { // GitLab: #L42 or #L42-50
	if start == "" {
		return ""
	}
	if end == "" {
		return "#L" + start
	}
	return "#L" + start + "-" + end
}

func anchorBB(start, end string) string { // Bitbucket: #lines-42 or #lines-42:50
	if start == "" {
		return ""
	}
	if end == "" {
		return "#lines-" + start
	}
	return "#lines-" + start + ":" + end
}

func anchorADO(start, end string) string { // Azure DevOps: query params
	if start == "" {
		return ""
	}
	if end == "" {
		end = start
	}
	return fmt.Sprintf("&line=%s&lineEnd=%s&lineStartColumn=1&lineEndColumn=1", start, end)
}

var providers = []provider{
	{
		match: func(h string) bool { return strings.Contains(h, "github") },
		treeURL: func(base, ref, path string) string {
			return pathJoin(base, "tree", ref, path)
		},
		commitURL: func(base, hash, path string) string {
			if path == "" {
				return pathJoin(base, "commit", hash)
			}
			return pathJoin(base, "blob", hash, path)
		},
		lineAnchor: anchorLN,
	},
	{
		match:       func(h string) bool { return strings.Contains(h, "gitlab") },
		rootSegment: "gitlab",
		treeURL: func(base, ref, path string) string {
			return pathJoin(base, "-/tree", ref, path)
		},
		commitURL: func(base, hash, path string) string {
			if path == "" {
				return pathJoin(base, "-/commit", hash)
			}
			return pathJoin(base, "-/blob", hash, path)
		},
		lineAnchor: anchorGL,
	},
	{
		match: func(h string) bool { return h == "bitbucket.org" },
		treeURL: func(base, ref, path string) string {
			return pathJoin(base, "src", ref, path)
		},
		commitURL: func(base, hash, path string) string {
			if path == "" {
				return pathJoin(base, "commits", hash)
			}
			return pathJoin(base, "src", hash, path)
		},
		lineAnchor: anchorBB,
	},
	{
		match: func(h string) bool {
			return h == "dev.azure.com" || strings.HasSuffix(h, ".visualstudio.com")
		},
		treeURL: func(base, ref, path string) string {
			if path == "" {
				return base + "?version=GB" + ref
			}
			return base + "?version=GB" + ref + "&path=/" + path
		},
		treeAtCommitURL: func(base, hash, path string) string {
			if path == "" {
				return base + "?version=GC" + hash
			}
			return base + "?version=GC" + hash + "&path=/" + path
		},
		commitURL: func(base, hash, path string) string {
			if path == "" {
				return pathJoin(base, "commit", hash)
			}
			return base + "?version=GC" + hash + "&path=/" + path
		},
		lineAnchor: anchorADO,
	},
	{
		match:       func(h string) bool { return strings.Contains(h, "gitea") },
		rootSegment: "gitea",
		treeURL: func(base, ref, path string) string {
			return pathJoin(base, "src/branch", ref, path)
		},
		treeAtCommitURL: func(base, hash, path string) string {
			return pathJoin(base, "src/commit", hash, path)
		},
		commitURL: func(base, hash, path string) string {
			if path == "" {
				return pathJoin(base, "commit", hash)
			}
			return pathJoin(base, "src/commit", hash, path)
		},
		lineAnchor: anchorLN,
	},
	{
		match:       func(h string) bool { return strings.Contains(h, "gogs") },
		rootSegment: "gogs",
		treeURL: func(base, ref, path string) string {
			return pathJoin(base, "src", ref, path)
		},
		commitURL: func(base, hash, path string) string {
			if path == "" {
				return pathJoin(base, "commit", hash)
			}
			return pathJoin(base, "src", hash, path)
		},
		lineAnchor: anchorLN,
	},
	{
		// remoteWebURL maps every CodeCommit remote to this console host.
		match: func(h string) bool { return strings.HasSuffix(h, "console.aws.amazon.com") },
		treeURL: func(base, ref, path string) string {
			if path == "" {
				return pathJoin(base, "browse/refs/heads", ref, "--") + "/"
			}
			return pathJoin(base, "browse/refs/heads", ref, "--", path)
		},
		treeAtCommitURL: func(base, hash, path string) string {
			if path == "" {
				return pathJoin(base, "browse", hash, "--") + "/"
			}
			return pathJoin(base, "browse", hash, "--", path)
		},
		commitURL: func(base, hash, path string) string {
			if path == "" {
				return pathJoin(base, "commit", hash)
			}
			return pathJoin(base, "browse", hash, "--", path)
		},
		lineAnchor: func(_, _ string) string { return "" }, // not supported
	},
}

// defaultProvider uses GitHub-style URLs as a fallback.
var defaultProvider = provider{
	treeURL: func(base, ref, path string) string {
		return pathJoin(base, "tree", ref, path)
	},
	commitURL: func(base, hash, path string) string {
		if path == "" {
			return pathJoin(base, "commit", hash)
		}
		return pathJoin(base, "blob", hash, path)
	},
	lineAnchor: anchorLN,
}

func detectProvider(baseURL string) provider {
	u, err := url.Parse(baseURL)
	if err != nil {
		return defaultProvider
	}
	host := strings.ToLower(u.Hostname())
	for _, p := range providers {
		if p.match(host) {
			return p
		}
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	for _, p := range providers {
		if p.rootSegment != "" && strings.EqualFold(first, p.rootSegment) {
			return p
		}
	}
	return defaultProvider
}

func buildWebURL(ctx repoContext, lineNumber, commitHash string) string {
	var startLine, endLine string
	if lineNumber != "" {
		parts := strings.SplitN(lineNumber, "-", 2)
		startLine = escapeURLSegment(parts[0])
		if len(parts) > 1 {
			endLine = escapeURLSegment(parts[1])
		}
	}

	p := detectProvider(ctx.baseURL)

	// Only the ref, the path and the hash are encoded. baseURL carries the
	// scheme and the host, which percent-encoding would destroy.
	ref := escapeURLPath(ctx.branch)
	relPath := escapeURLPath(ctx.relPath)

	var webURL string
	switch {
	case commitHash != "":
		webURL = p.commitURL(ctx.baseURL, escapeURLSegment(commitHash), relPath)
	case ctx.commit != "" && p.treeAtCommitURL != nil:
		webURL = p.treeAtCommitURL(ctx.baseURL, escapeURLSegment(ctx.commit), relPath)
	case ctx.commit != "":
		webURL = p.treeURL(ctx.baseURL, escapeURLSegment(ctx.commit), relPath)
	default:
		webURL = p.treeURL(ctx.baseURL, ref, relPath)
	}

	return webURL + p.lineAnchor(startLine, endLine)
}

// remoteWebURL turns a git remote URL into the web base URL of the repository.
//
// Credentials are dropped so they never reach stdout, the clipboard or the
// browser, and an SSH port is dropped because it says nothing about the web
// one. A remote that names no host (a local path, file://) is an error: the
// result goes to the OS opener, which would open or run it as a file.
func remoteWebURL(remote string) (string, error) {
	scheme, host, path, ok := splitRemote(remote)
	if !ok || host == "" || strings.HasPrefix(host, "-") || strings.ContainsAny(host, " \t/\\") {
		return "", errors.New("remote URL does not point at a web host") // never echo it: it may carry credentials
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	host, path = forgeWebLocation(strings.ToLower(host), path)
	return scheme + "://" + pathJoin(host, path), nil
}

// splitRemote splits the remote forms git accepts into the scheme the web URL
// keeps, the host and the repository path.
func splitRemote(remote string) (scheme, host, path string, ok bool) {
	// git-remote-codecommit: codecommit::<region>://[<profile>@]<repo>
	if rest, isCC := strings.CutPrefix(remote, "codecommit::"); isCC {
		region, repo, found := strings.Cut(rest, "://")
		if !found || region == "" {
			return "", "", "", false
		}
		if i := strings.LastIndexByte(repo, '@'); i >= 0 {
			repo = repo[i+1:]
		}
		return "https", region + ".console.aws.amazon.com", "codesuite/codecommit/repositories/" + repo, true
	}

	if strings.Contains(remote, "://") {
		u, err := url.Parse(remote)
		if err != nil {
			return "", "", "", false
		}
		switch u.Scheme {
		case "http", "https":
			return u.Scheme, u.Host, u.EscapedPath(), true // u.Host keeps the web port, not the userinfo
		case "ssh", "git", "git+ssh", "ssh+git":
			return "https", bracketIPv6(u.Hostname()), u.EscapedPath(), true
		}
		return "", "", "", false
	}

	// scp-like with a bracketed host: [user@][2001:db8::1]:path, or git's
	// [host:port]:path, whose port is not the web one either.
	if open := strings.IndexByte(remote, '['); open >= 0 && (open == 0 || remote[open-1] == '@') &&
		!strings.ContainsAny(remote[:open], ":/") {
		end := strings.Index(remote[open:], "]:")
		if end < 0 {
			return "", "", "", false
		}
		host = remote[open+1 : open+end]
		if net.ParseIP(host) == nil {
			if i := strings.LastIndexByte(host, ':'); i >= 0 {
				host = host[:i]
			}
		}
		return "https", bracketIPv6(host), remote[open+end+2:], true
	}

	// scp-like [user@]host:path. git reads it so only when the colon comes
	// before any slash, and a one-letter host is a Windows drive.
	colon := strings.IndexByte(remote, ':')
	slash := strings.IndexByte(remote, '/')
	if colon <= 0 || (slash >= 0 && slash < colon) {
		return "", "", "", false
	}
	host = remote[:colon]
	if i := strings.LastIndexByte(host, '@'); i >= 0 {
		host = host[i+1:]
	}
	if len(host) == 1 {
		return "", "", "", false
	}
	return "https", host, remote[colon+1:], true
}

// forgeWebLocation maps the git endpoints whose web UI lives elsewhere.
func forgeWebLocation(host, path string) (string, string) {
	parts := strings.Split(path, "/")
	switch {
	case host == "ssh.dev.azure.com" && len(parts) == 4 && parts[0] == "v3":
		// v3/<org>/<project>/<repo>
		return "dev.azure.com", pathJoin(parts[1], parts[2], "_git", parts[3])
	case host == "vs-ssh.visualstudio.com" && len(parts) == 4 && parts[0] == "v3":
		return parts[1] + ".visualstudio.com", pathJoin(parts[2], "_git", parts[3])
	case strings.HasPrefix(host, "git-codecommit.") && strings.HasSuffix(host, ".amazonaws.com") &&
		len(parts) == 3 && parts[0] == "v1" && parts[1] == "repos":
		// git-codecommit.<region>.amazonaws.com/v1/repos/<repo>
		region := strings.TrimSuffix(strings.TrimPrefix(host, "git-codecommit."), ".amazonaws.com")
		return region + ".console.aws.amazon.com", pathJoin("codesuite/codecommit/repositories", parts[2])
	}
	return host, path
}

// bracketIPv6 restores the brackets an IPv6 literal needs inside a URL, which
// url.Hostname and the scp-like parsing strip.
func bracketIPv6(host string) string {
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}
