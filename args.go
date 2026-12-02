package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"
)

type config struct {
	help       bool
	version    bool
	remoteName string
	copy       bool
	print      bool
	line       string
	commit     string
	completion string // "auto" = detect from $SHELL, "bash"/"zsh"/"fish" = explicit
	paths      []string
}

func usage(w io.Writer) {
	_, _ = fmt.Fprint(w, `Usage: gopen [flags] [path]

Open a Git repository path in the browser at the current branch.

Flags:
  -h, --help           Show this help
  -v, --version        Print version information
  -c, --copy           Copy URL to clipboard instead of opening browser
  -p, --print          Print the URL to stdout and exit (no browser, no clipboard)
                       Takes precedence over -c/--copy when both are given
  -r, --remote <name>  Git remote to use (default: origin)
  -l, --line <n[-m]>   Highlight line or range (e.g. 42 or 42-50)
      --commit <hash>  Open a specific commit or file at that commit
      --completion [shell]  Output shell completion script (bash, zsh, fish)

Examples:
  gopen                        # current directory
  gopen main.go                # file on current branch
  gopen main.go -l 42          # file at line 42
  gopen -p main.go             # print URL, useful in scripts
  gopen --commit abc1234       # commit page
  gopen --commit abc1234 -c    # copy commit URL
  gopen --completion           # shell completion script (auto-detected)
  gopen --completion=zsh       # zsh completion script
`)
}

// parseArgs parses flags and positional arguments in any order.
// Supports: --flag value, --flag=value, -f value, -fvalue (for -l/-r).
func parseArgs(args []string) (config, error) {
	cfg := config{remoteName: "origin"}

	for i := 0; i < len(args); i++ {
		arg := args[i]

		// nextVal advances i and returns the next argument as a flag value.
		nextVal := func() (string, error) {
			i++
			if i >= len(args) {
				return "", fmt.Errorf("flag %s requires a value", arg)
			}
			return args[i], nil
		}

		switch arg {
		case "-h", "--help":
			cfg.help = true
		case "-v", "--version":
			cfg.version = true
		case "-c", "--copy":
			cfg.copy = true
		case "-p", "--print":
			cfg.print = true
		case "-r", "--remote":
			v, err := nextVal()
			if err != nil {
				return cfg, err
			}
			cfg.remoteName = v
		case "-l", "--line":
			v, err := nextVal()
			if err != nil {
				return cfg, err
			}
			cfg.line = v
		case "--commit":
			v, err := nextVal()
			if err != nil {
				return cfg, err
			}
			cfg.commit = v
		case "--completion":
			// Optional shell arg: --completion [bash|zsh|fish]
			if i+1 < len(args) && isKnownShell(args[i+1]) {
				i++
				cfg.completion = args[i]
			} else {
				cfg.completion = "auto"
			}
		case "--":
			cfg.paths = append(cfg.paths, args[i+1:]...)
			return cfg, validate(cfg)
		default:
			switch {
			case strings.HasPrefix(arg, "--remote="):
				cfg.remoteName = arg[len("--remote="):]
			case strings.HasPrefix(arg, "--line="):
				cfg.line = arg[len("--line="):]
			case strings.HasPrefix(arg, "--commit="):
				cfg.commit = arg[len("--commit="):]
			case strings.HasPrefix(arg, "--completion="):
				cfg.completion = arg[len("--completion="):]
				if !isKnownShell(cfg.completion) {
					return cfg, fmt.Errorf("unknown shell %q for --completion (want bash, zsh or fish)", cfg.completion)
				}
			case len(arg) > 2 && arg[0] == '-' && arg[1] == 'r':
				cfg.remoteName = arg[2:] // -rorigin
			case len(arg) > 2 && arg[0] == '-' && arg[1] == 'l':
				cfg.line = arg[2:] // -l42
			case strings.HasPrefix(arg, "-"):
				return cfg, fmt.Errorf("unknown flag: %s", arg)
			default:
				cfg.paths = append(cfg.paths, arg)
			}
		}
	}
	return cfg, validate(cfg)
}

// validate rejects the values parseArgs accepts syntactically but that would
// otherwise be ignored or turned into a broken URL.
func validate(cfg config) error {
	if len(cfg.paths) > 1 {
		return fmt.Errorf("only one path can be opened, got %d", len(cfg.paths))
	}
	if cfg.line != "" && !isLineRange(cfg.line) {
		return fmt.Errorf("invalid line %q (want N or N-M, with N <= M)", cfg.line)
	}
	return nil
}

// isLineRange reports whether s is "N" or "N-M" with 1 <= N <= M.
func isLineRange(s string) bool {
	startStr, endStr, isRange := strings.Cut(s, "-")
	start, ok := parseLineNumber(startStr)
	if !ok {
		return false
	}
	if !isRange {
		return true
	}
	end, ok := parseLineNumber(endStr)
	return ok && end >= start
}

func parseLineNumber(s string) (int, bool) {
	if s == "" || strings.TrimLeft(s, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= 1
}

func isKnownShell(s string) bool {
	return s == "bash" || s == "zsh" || s == "fish"
}
