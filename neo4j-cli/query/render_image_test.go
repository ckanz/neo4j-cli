// Copyright (c) "Neo4j"
// Neo4j Sweden AB [http://neo4j.com]

package query

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/neo4j/cli/common/clicfg"
	"github.com/neo4j/cli/common/clierr"
	"github.com/neo4j/cli/test/utils/testfs"
)

// stubPNG is a minimal byte slice the nvl-cli seam returns. The first eight
// bytes are the real PNG signature so any downstream `file`-style sniffing
// in tests still says "PNG".
var stubPNG = []byte("\x89PNG\r\n\x1a\nstub-image-bytes")

// withNvlCliRunner installs a stub that records every payload it received
// and returns either the stubPNG bytes or the supplied error. Returns a
// pointer to the call log so tests can assert on it after renderImage runs.
func withNvlCliRunner(t *testing.T, returnErr error) *[][]byte {
	t.Helper()
	orig := nvlCliRunnerFn
	var calls [][]byte
	nvlCliRunnerFn = func(_ context.Context, payload []byte) ([]byte, error) {
		// Copy because callers reuse buffers.
		cp := make([]byte, len(payload))
		copy(cp, payload)
		calls = append(calls, cp)
		if returnErr != nil {
			return nil, returnErr
		}
		return stubPNG, nil
	}
	t.Cleanup(func() { nvlCliRunnerFn = orig })
	return &calls
}

// withViewerRunner installs a stub that records the argv and PNG bytes it
// was called with. Used to assert the orchestrator hands the same bytes to
// the viewer that nvl-cli emitted (and only when the user opted in).
type viewerCall struct {
	Argv []string
	PNG  []byte
}

func withViewerRunner(t *testing.T, returnErr error) *[]viewerCall {
	t.Helper()
	orig := viewerRunnerFn
	var calls []viewerCall
	viewerRunnerFn = func(_ context.Context, argv []string, png []byte) error {
		calls = append(calls, viewerCall{Argv: append([]string(nil), argv...), PNG: append([]byte(nil), png...)})
		return returnErr
	}
	t.Cleanup(func() { viewerRunnerFn = orig })
	return &calls
}

// renderImageHarness constructs the minimum cobra.Command + clicfg.Config
// needed to drive renderImage directly. Tests bypass runQuery here because
// we want hermetic coverage of the post-result orchestration only.
type renderImageHarness struct {
	cfg *clicfg.Config
	cmd *cobra.Command
	fs  afero.Fs
}

func newRenderImageHarness(t *testing.T) *renderImageHarness {
	t.Helper()
	fs, err := testfs.GetTestFs(`{"format":"json"}`, "{}")
	require.NoError(t, err)
	cfg := clicfg.NewConfig(fs, "test", clicfg.QueryScope)
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	return &renderImageHarness{cfg: cfg, cmd: cmd, fs: fs}
}

// sampleResult returns a small queryResult covering a node-rel-node row.
// Used by every test in this file so the JSON payload golden bytes are
// stable across cases.
func sampleResult() *queryResult {
	return &queryResult{
		Columns: []string{"n", "r", "m"},
		Rows: [][]any{{
			makeNode("4:abc:1", []string{"Person"}, map[string]any{"name": "Alice"}),
			makeRel("5:abc:10", "KNOWS", "4:abc:1", "4:abc:2", nil),
			makeNode("4:abc:2", []string{"Person"}, map[string]any{"name": "Bob"}),
		}},
	}
}

// TestRenderImage_WritesFile checks the disk-write branch in isolation: the
// resolved (absolute) path lands on the in-memory fs with the bytes the
// nvl-cli stub emitted.
func TestRenderImage_WritesFile(t *testing.T) {
	h := newRenderImageHarness(t)
	calls := withNvlCliRunner(t, nil)

	// Ensure parent dir exists on the memfs (writeImageFile refuses to
	// auto-create deep ancestry).
	require.NoError(t, h.fs.MkdirAll("/tmp", 0o755))

	outcome, err := renderImage(h.cmd, h.cfg, sampleResult(), "/tmp/graph.png", nil)
	require.NoError(t, err)
	assert.Equal(t, 2, outcome.NodeCount)
	assert.Equal(t, 1, outcome.RelCount)
	assert.Equal(t, "/tmp/graph.png", outcome.WrotePath)
	assert.False(t, outcome.Viewed)

	got, err := afero.ReadFile(h.fs, "/tmp/graph.png")
	require.NoError(t, err)
	assert.Equal(t, stubPNG, got)

	// Verify the JSON payload handed to nvl-cli has the NVL-compatible
	// field names — the most likely regression class is someone renaming
	// startNodeId → from.
	require.Len(t, *calls, 1)
	var decoded NVLGraphPayload
	require.NoError(t, json.Unmarshal((*calls)[0], &decoded))
	assert.Len(t, decoded.Nodes, 2)
	assert.Len(t, decoded.Relationships, 1)
	assert.Equal(t, "4:abc:1", decoded.Relationships[0].From)
	assert.Equal(t, "4:abc:2", decoded.Relationships[0].To)
}

// TestRenderImage_PipesToViewer asserts the viewer seam is called with the
// SAME PNG bytes nvl-cli produced, and only when the user supplied an argv.
func TestRenderImage_PipesToViewer(t *testing.T) {
	h := newRenderImageHarness(t)
	withNvlCliRunner(t, nil)
	calls := withViewerRunner(t, nil)

	outcome, err := renderImage(h.cmd, h.cfg, sampleResult(), "", []string{"chafa", "-s", "80x40"})
	require.NoError(t, err)
	assert.Empty(t, outcome.WrotePath)
	assert.True(t, outcome.Viewed)
	require.Len(t, *calls, 1)
	assert.Equal(t, []string{"chafa", "-s", "80x40"}, (*calls)[0].Argv)
	assert.Equal(t, stubPNG, (*calls)[0].PNG)
}

// TestRenderImage_FileAndViewerCombined exercises the dual-sink path: when
// the user passes --output-image AND --show together, the bytes must reach
// both the disk and the viewer from a single nvl-cli invocation.
func TestRenderImage_FileAndViewerCombined(t *testing.T) {
	h := newRenderImageHarness(t)
	nvlCalls := withNvlCliRunner(t, nil)
	viewerCalls := withViewerRunner(t, nil)
	require.NoError(t, h.fs.MkdirAll("/tmp", 0o755))

	outcome, err := renderImage(h.cmd, h.cfg, sampleResult(), "/tmp/graph.png", []string{"imgcat"})
	require.NoError(t, err)
	assert.Equal(t, "/tmp/graph.png", outcome.WrotePath)
	assert.True(t, outcome.Viewed)

	// One nvl-cli call, one viewer call, identical PNG.
	require.Len(t, *nvlCalls, 1)
	require.Len(t, *viewerCalls, 1)
	disk, err := afero.ReadFile(h.fs, "/tmp/graph.png")
	require.NoError(t, err)
	assert.Equal(t, disk, (*viewerCalls)[0].PNG)
}

// TestRenderImage_NvlCliError propagates the seam error straight up so the
// caller can render the appropriate exit code. The viewer must NOT be
// invoked when the render itself failed.
func TestRenderImage_NvlCliError(t *testing.T) {
	h := newRenderImageHarness(t)
	withNvlCliRunner(t, errors.New("nvl-cli boom"))
	calls := withViewerRunner(t, nil)
	_, err := renderImage(h.cmd, h.cfg, sampleResult(), "", []string{"imgcat"})
	require.Error(t, err)
	assert.Empty(t, *calls)
}

// TestRenderImage_MissingParentDir returns a usage error rather than letting
// afero create the parent silently — surprise directory creation is a
// frequent footgun and exit code 2 makes it actionable.
func TestRenderImage_MissingParentDir(t *testing.T) {
	h := newRenderImageHarness(t)
	withNvlCliRunner(t, nil)
	_, err := renderImage(h.cmd, h.cfg, sampleResult(), "/does/not/exist/graph.png", nil)
	require.Error(t, err)
	var ce *clierr.CLIError
	assert.True(t, errors.As(err, &ce))
}

// TestRunNvlCli_MissingBinary covers the unhappy path of the production
// runNvlCli implementation by swapping the binary name to something that
// definitely is not on PATH. The error class must be *clierr.CLIError so
// exit code 2 is returned (per the agent-context error map).
func TestRunNvlCli_MissingBinary(t *testing.T) {
	// Temporarily empty PATH so even a real `nvl-cli` install can't fool
	// the lookup; restore via t.Cleanup.
	t.Setenv("PATH", "")
	// Use the real production function (NOT the seam).
	_, err := runNvlCli(context.Background(), []byte("{}"))
	require.Error(t, err)
	var ce *clierr.CLIError
	assert.True(t, errors.As(err, &ce), "expected *clierr.CLIError, got %T", err)
}

// TestExpandImagePath_Tilde covers the home expansion branch with a stubbed
// homeDirFnImage so the test doesn't depend on the developer's actual
// $HOME. Empty input is preserved as empty (callers gate on that).
func TestExpandImagePath_Tilde(t *testing.T) {
	orig := homeDirFnImage
	homeDirFnImage = func() (string, error) { return "/home/test", nil }
	t.Cleanup(func() { homeDirFnImage = orig })

	got, err := expandImagePath("~/graphs/out.png")
	require.NoError(t, err)
	assert.Equal(t, filepath.Clean("/home/test/graphs/out.png"), got)

	got2, err := expandImagePath("")
	require.NoError(t, err)
	assert.Equal(t, "", got2)
}

// TestDescribeOutcome_SinkCombinations locks the wording of the summary line
// so a downstream tool grepping for "rendered " keeps working across sink
// combinations.
func TestDescribeOutcome_SinkCombinations(t *testing.T) {
	tcs := []struct {
		name    string
		outcome imageOutcome
		want    string
	}{
		{
			name:    "file only",
			outcome: imageOutcome{NodeCount: 2, RelCount: 1, WrotePath: "/tmp/g.png"},
			want:    "rendered 2 nodes and 1 relationships to /tmp/g.png",
		},
		{
			name:    "viewer only",
			outcome: imageOutcome{NodeCount: 5, RelCount: 3, Viewed: true},
			want:    "rendered 5 nodes and 3 relationships (piped to viewer)",
		},
		{
			name:    "file and viewer",
			outcome: imageOutcome{NodeCount: 0, RelCount: 0, WrotePath: "/tmp/g.png", Viewed: true},
			want:    "rendered 0 nodes and 0 relationships to /tmp/g.png (and piped to viewer)",
		},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, describeOutcome(tc.outcome))
		})
	}
}
