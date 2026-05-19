// Copyright (c) "Neo4j"
// Neo4j Sweden AB [http://neo4j.com]

package query

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spf13/afero"
	"github.com/spf13/cobra"

	"github.com/neo4j/cli/common/clicfg"
	"github.com/neo4j/cli/common/clierr"
)

// nvlCliBinary is the name of the upstream renderer binary as installed by
// `npm link` from https://github.com/neo-technology/nvl-cli. Centralised here
// so tests can match the lookup and any future rename is a one-line change.
const nvlCliBinary = "nvl-cli"

// nvlCliRunnerFn is the test seam for the `nvl-cli` subprocess invocation.
// Production calls runNvlCli, which shells out and streams JSON in / PNG out.
// Tests inject a stub that records the JSON it received and returns a fixed
// PNG byte slice without touching the real filesystem or Node runtime.
var nvlCliRunnerFn = runNvlCli

// homeDirFnImage is the test seam for `~` expansion in `--output-image`. It
// mirrors the same pattern used in the docker package without sharing the
// same variable (each package owns its own seam to avoid cross-package test
// coupling).
var homeDirFnImage = os.UserHomeDir

// imageOutcome carries the side-effects of an image render. It is the value
// returned by renderImage so the caller can emit a single, stable summary
// line (`rendered N nodes and M relationships ...`) regardless of which
// output sinks (file, viewer, both) were selected. Keeping the messaging at
// the caller's layer means rendering remains a pure-ish side-effect helper.
type imageOutcome struct {
	NodeCount int
	RelCount  int
	WrotePath string // empty when no file write was requested
	Viewed    bool
}

// renderImage is the orchestrator behind the `--output-image` / `--show` /
// `--show-with` flag cluster. It marshals the result into the NVL payload,
// pipes it through `nvl-cli` for PNG bytes, then dispatches those bytes to
// any combination of disk (outputPath) and a terminal image viewer
// (viewerArgv). Either dispatch is optional; at least one is required.
//
// The render-once-dispatch-many shape means the user can combine
// `--output-image graph.png --show` and only pay the cost of the Node
// subprocess once.
func renderImage(
	cmd *cobra.Command,
	cfg *clicfg.Config,
	res *queryResult,
	outputPath string,
	viewerArgv []string,
) (imageOutcome, error) {
	payload := mapResultToNVLGraph(res)
	body, err := json.Marshal(payload)
	if err != nil {
		// json.Marshal of a payload built from driver values cannot fail in
		// practice; surface it as upstream so the unexpected case still
		// returns a usable error code.
		return imageOutcome{}, fmt.Errorf("query: marshal NVL payload: %w", err)
	}

	png, err := nvlCliRunnerFn(cmd.Context(), body)
	if err != nil {
		return imageOutcome{}, err
	}

	outcome := imageOutcome{
		NodeCount: len(payload.Nodes),
		RelCount:  len(payload.Relationships),
	}

	if outputPath != "" {
		resolved, err := writeImageFile(cfg.Aura.Fs(), outputPath, png)
		if err != nil {
			return outcome, err
		}
		outcome.WrotePath = resolved
	}

	if len(viewerArgv) > 0 {
		if err := viewerRunnerFn(cmd.Context(), viewerArgv, png); err != nil {
			return outcome, fmt.Errorf("query: viewer %q failed: %w", viewerArgv[0], err)
		}
		outcome.Viewed = true
	}

	return outcome, nil
}

// runNvlCli is the production implementation of the nvl-cli subprocess. It
// performs a PATH lookup first so a missing binary surfaces as a clean
// `clierr.NewUsageError` (exit code 2) instead of a generic exec failure.
//
// The JSON payload is piped via cmd.Stdin = bytes.NewReader(...) — there is
// no goroutine on the write side because:
//   - the payload size is bounded by --max-rows (default 100)
//   - exec.Cmd's stdin pump runs internally and drains the reader for us
//   - skipping the goroutine eliminates a class of deadlock if the child
//     exits before consuming the full input
//
// nvl-cli requires NO command-line arguments when reading from stdin
// (process.stdin.isTTY === false triggers pipe mode); passing flags would
// trigger the upstream parser's `Unknown option` error.
func runNvlCli(ctx context.Context, payload []byte) ([]byte, error) {
	if _, err := exec.LookPath(nvlCliBinary); err != nil {
		return nil, clierr.NewUsageError(
			"'%s' binary not found on PATH; install it from "+
				"https://github.com/neo-technology/nvl-cli "+
				"(clone, then run 'npm install' and 'npm link')",
			nvlCliBinary)
	}

	c := exec.CommandContext(ctx, nvlCliBinary)
	c.Stdin = bytes.NewReader(payload)
	var stderr bytes.Buffer
	c.Stderr = &stderr
	out, err := c.Output()
	if err != nil {
		return nil, fmt.Errorf(
			"query: %s failed: %w (stderr: %s)",
			nvlCliBinary, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// writeImageFile resolves the output path (with `~` and `$VAR` expansion)
// and writes the PNG bytes via the supplied afero.Fs so unit tests can use
// MemMapFs without touching the developer's real filesystem.
//
// The parent directory must already exist — auto-creating ancestry would be
// surprising for a flag whose primary use is "drop the PNG next to my
// working files". Missing-parent surfaces as a `clierr.NewUsageError` so the
// user gets exit code 2 and an actionable message.
func writeImageFile(fs afero.Fs, outputPath string, png []byte) (string, error) {
	resolved, err := expandImagePath(outputPath)
	if err != nil {
		return "", clierr.NewUsageError("invalid --output-image path %q: %v", outputPath, err)
	}

	dir := filepath.Dir(resolved)
	if dir != "" && dir != "." {
		info, err := fs.Stat(dir)
		if err != nil || !info.IsDir() {
			return "", clierr.NewUsageError(
				"--output-image parent directory %q does not exist; "+
					"create it first (e.g. mkdir -p %q)",
				dir, dir)
		}
	}

	if err := afero.WriteFile(fs, resolved, png, 0o644); err != nil {
		return "", fmt.Errorf("query: write %s: %w", resolved, err)
	}
	return resolved, nil
}

// expandImagePath mirrors the docker package's expandHostPath: it resolves a
// leading `~`/`~/` against the operator's home directory and expands any
// embedded environment variables, finally normalising to an absolute path.
// Empty input is preserved as empty (callers gate on that earlier).
func expandImagePath(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	if s == "~" || strings.HasPrefix(s, "~/") || strings.HasPrefix(s, `~\`) {
		home, err := homeDirFnImage()
		if err != nil {
			return "", fmt.Errorf("expand ~: %w", err)
		}
		if s == "~" {
			s = home
		} else {
			s = filepath.Join(home, s[2:])
		}
	}
	s = os.ExpandEnv(s)
	abs, err := filepath.Abs(s)
	if err != nil {
		return "", fmt.Errorf("resolve absolute path: %w", err)
	}
	return abs, nil
}

// describeOutcome composes the single stderr summary line emitted after a
// successful render. The wording is consistent across all three sinks so
// downstream tooling can grep for `rendered ` regardless of whether the user
// asked for a file write, a viewer pipe, or both.
func describeOutcome(o imageOutcome) string {
	var b strings.Builder
	fmt.Fprintf(&b, "rendered %d nodes and %d relationships", o.NodeCount, o.RelCount)
	switch {
	case o.WrotePath != "" && o.Viewed:
		fmt.Fprintf(&b, " to %s (and piped to viewer)", o.WrotePath)
	case o.WrotePath != "":
		fmt.Fprintf(&b, " to %s", o.WrotePath)
	case o.Viewed:
		b.WriteString(" (piped to viewer)")
	}
	return b.String()
}
