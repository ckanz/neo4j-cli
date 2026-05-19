// Copyright (c) "Neo4j"
// Neo4j Sweden AB [http://neo4j.com]

package query

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/google/shlex"
	"github.com/spf13/cobra"

	"github.com/neo4j/cli/common/clierr"
	commonoutput "github.com/neo4j/cli/common/output"
)

// envFn is the test seam for environment-variable lookup. Tests can stub it
// to simulate any terminal-identity hint combination without mutating the
// real process environment (which would leak across parallel test runs).
var envFn = os.Getenv

// lookPathFn is the test seam for binary discovery on PATH. Tests register a
// map of "available" binaries to drive the auto-detection precedence
// branches deterministically.
var lookPathFn = exec.LookPath

// stdoutIsTTYFn is the test seam for terminal detection on stdout. Production
// delegates to common/output's StdoutIsTerminal so a single seam swap covers
// the rest of the CLI; tests of the viewer path override this in isolation.
var stdoutIsTTYFn = func(w io.Writer) bool {
	return commonoutput.StdoutIsTerminal(w)
}

// viewerRunnerFn is the test seam for the viewer subprocess invocation. The
// production implementation runs the resolved argv with the PNG bytes on
// stdin and lets stdout flow back to the real terminal (so image-protocol
// escape sequences reach the emulator).
var viewerRunnerFn = runViewer

// envViewerOverride is the env var users set to short-circuit auto-detection.
// The value is shell-split with shlex, so flags like `chafa -s 80x40` work
// out of the box.
const envViewerOverride = "NEO4J_CLI_IMAGE_VIEWER"

// resolveViewerFromFlags translates the `--show` / `--show-with` flag pair
// into a viewer argv ready for runViewer. It returns (nil, false, nil) when
// neither flag is set so callers can branch with a single boolean check.
//
// --show-with wins over --show: if both are provided the explicit command is
// what the user asked for. An empty --show-with value behaves like the flag
// not being set so `--show --show-with ""` still auto-detects.
func resolveViewerFromFlags(cmd *cobra.Command) ([]string, bool, error) {
	showWith := ""
	if f := cmd.Flag("show-with"); f != nil {
		showWith = f.Value.String()
	}
	show := false
	if f := cmd.Flag("show"); f != nil {
		show = f.Value.String() == "true"
	}

	if showWith != "" {
		argv, err := shlex.Split(showWith)
		if err != nil {
			return nil, true, clierr.NewUsageError(
				"invalid --show-with value %q: %v", showWith, err)
		}
		if len(argv) == 0 {
			return nil, true, clierr.NewUsageError(
				"--show-with value %q has no command", showWith)
		}
		return argv, true, nil
	}
	if show {
		argv, err := resolveViewer()
		if err != nil {
			return nil, true, err
		}
		return argv, true, nil
	}
	return nil, false, nil
}

// resolveViewer picks a terminal image viewer using the published precedence:
//
//  1. $NEO4J_CLI_IMAGE_VIEWER if set (user override, always wins)
//  2. Terminal-identity hints — only honoured when the matching binary is
//     present on PATH so a mis-identified terminal silently falls through to
//     the PATH fallback list instead of producing escape-byte garbage
//  3. PATH fallback in declining preference: imgcat → wezterm imgcat
//     → kitten icat → kitty +kitten icat → chafa → viu → timg
//
// Returns a usage error when nothing matches so the caller can surface a
// clean exit code 2 with an actionable suggestion.
func resolveViewer() ([]string, error) {
	if override := envFn(envViewerOverride); override != "" {
		argv, err := shlex.Split(override)
		if err != nil {
			return nil, clierr.NewUsageError(
				"invalid $%s value %q: %v", envViewerOverride, override, err)
		}
		if len(argv) == 0 {
			return nil, clierr.NewUsageError(
				"$%s is set but empty after parsing", envViewerOverride)
		}
		return argv, nil
	}

	// Terminal-identity hints. Each branch checks that the candidate binary
	// is actually on PATH; otherwise it falls through to the generic
	// fallback list so a misconfigured terminal env-var doesn't lock us into
	// an unusable choice.
	termProg := envFn("TERM_PROGRAM")
	lcTerm := envFn("LC_TERMINAL")
	term := envFn("TERM")
	kittyWindow := envFn("KITTY_WINDOW_ID")
	ghosttyDir := envFn("GHOSTTY_RESOURCES_DIR")

	if termProg == "iTerm.app" || lcTerm == "iTerm2" {
		if argv, ok := viewerOnPath("imgcat"); ok {
			return argv, nil
		}
	}
	if termProg == "WezTerm" {
		if argv, ok := viewerOnPath("wezterm", "imgcat"); ok {
			return argv, nil
		}
	}
	if term == "xterm-kitty" || kittyWindow != "" || ghosttyDir != "" {
		if argv, ok := viewerOnPath("kitten", "icat"); ok {
			return argv, nil
		}
		if argv, ok := viewerOnPath("kitty", "+kitten", "icat"); ok {
			return argv, nil
		}
	}

	// PATH fallback. The order encodes "use the most fidelity-preserving
	// viewer available": native iTerm/Kitty/WezTerm protocols first, then
	// the sixel/blocks family in decreasing typical capability.
	candidates := [][]string{
		{"imgcat"},
		{"wezterm", "imgcat"},
		{"kitten", "icat"},
		{"kitty", "+kitten", "icat"},
		{"chafa"},
		{"viu"},
		{"timg"},
	}
	for _, c := range candidates {
		if argv, ok := viewerOnPath(c...); ok {
			return argv, nil
		}
	}

	return nil, clierr.NewUsageError(
		"no terminal image viewer found on PATH; install one of " +
			"imgcat, wezterm, kitten, chafa, viu, or timg, " +
			"set $" + envViewerOverride + " to a viewer command, " +
			"or use --show-with \"<cmd>\" / --output-image <path>")
}

// viewerOnPath returns (argv, true) when the leading argv[0] is on PATH.
// The remaining args are passed through unchanged so callers can encode
// fixed subcommand shapes like `wezterm imgcat` and `kitty +kitten icat`
// in a single helper invocation.
func viewerOnPath(args ...string) ([]string, bool) {
	if len(args) == 0 {
		return nil, false
	}
	if _, err := lookPathFn(args[0]); err != nil {
		return nil, false
	}
	out := make([]string, len(args))
	copy(out, args)
	return out, true
}

// runViewer spawns the resolved viewer command with the PNG bytes on stdin.
// stdout/stderr are wired to the real os.Stdout / os.Stderr so any inline
// image-protocol escape sequences reach the controlling terminal rather
// than being captured by cobra's stdout buffer (which would render them as
// literal text on a subsequent Println).
func runViewer(ctx context.Context, argv []string, png []byte) error {
	if len(argv) == 0 {
		return fmt.Errorf("viewer argv is empty")
	}
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.Stdin = bytes.NewReader(png)
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	return c.Run()
}
