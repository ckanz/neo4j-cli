// Copyright (c) "Neo4j"
// Neo4j Sweden AB [http://neo4j.com]

package query

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v6/neo4j"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/neo4j/cli/common/clierr"
	commonoutput "github.com/neo4j/cli/common/output"
)

// withStdoutTTY pins the stdoutIsTTYFn seam (used by runImageRender for
// --show refusal) to a fixed bool value for the duration of the test.
func withStdoutTTY(t *testing.T, isTTY bool) {
	t.Helper()
	orig := stdoutIsTTYFn
	stdoutIsTTYFn = func(io.Writer) bool { return isTTY }
	t.Cleanup(func() { stdoutIsTTYFn = orig })
}

// TestRunQuery_OutputImage_HappyPath wires the seamRouter for a real
// node-rel-node result and asserts that --output-image short-circuits the
// text renderer entirely (stdout empty) and writes the stub PNG to the
// configured in-memory fs.
func TestRunQuery_OutputImage_HappyPath(t *testing.T) {
	r := newSeamRouter()
	r.resp["EXPLAIN MATCH (n)-[r]->(m) RETURN n,r,m"] = makeExplainResponse(neo4j.QueryTypeReadOnly)
	r.resp["MATCH (n)-[r]->(m) RETURN n,r,m"] = makeQueryResponse(
		[]string{"n", "r", "m"},
		[][]any{{
			makeNode("4:abc:1", []string{"Person"}, map[string]any{"name": "Alice"}),
			makeRel("5:abc:10", "KNOWS", "4:abc:1", "4:abc:2", nil),
			makeNode("4:abc:2", []string{"Person"}, map[string]any{"name": "Bob"}),
		}},
	)
	r.install(t)
	withNvlCliRunner(t, nil)

	h := newRunHarness(t, "json")
	require.NoError(t, h.cfg.Aura.Fs().MkdirAll("/tmp", 0o755))

	err := h.execute(t,
		"--uri=neo4j://example:7687",
		"--password=pw",
		"--output-image=/tmp/out.png",
		"MATCH (n)-[r]->(m) RETURN n,r,m",
	)
	require.NoError(t, err)

	// stdout must be empty — the text renderer was bypassed.
	assert.Empty(t, h.stdout.String(), "image render must not also print rows")

	// The PNG bytes from the nvl-cli stub landed on the memfs.
	got, err := afero.ReadFile(h.cfg.Aura.Fs(), "/tmp/out.png")
	require.NoError(t, err)
	assert.Equal(t, stubPNG, got)

	// Summary line on stderr.
	assert.Contains(t, h.stderr.String(), "rendered 2 nodes and 1 relationships")
	assert.Contains(t, h.stderr.String(), "/tmp/out.png")
}

// TestRunQuery_ShowRequiresTTY: --show without a terminal stdout returns a
// usage error before any nvl-cli subprocess is invoked, so users piping the
// command into another process get a clear actionable message instead of a
// terminal full of garbage escape sequences.
func TestRunQuery_ShowRequiresTTY(t *testing.T) {
	r := newSeamRouter()
	r.resp["EXPLAIN RETURN 1"] = makeExplainResponse(neo4j.QueryTypeReadOnly)
	r.resp["RETURN 1"] = makeQueryResponse([]string{"n"}, [][]any{{int64(1)}})
	r.install(t)

	// nvl-cli must NOT be called when the TTY check fails.
	nvlCalled := false
	orig := nvlCliRunnerFn
	nvlCliRunnerFn = func(context.Context, []byte) ([]byte, error) {
		nvlCalled = true
		return stubPNG, nil
	}
	t.Cleanup(func() { nvlCliRunnerFn = orig })

	withStdoutTTY(t, false)
	withEnvFn(t, map[string]string{})
	withLookPathFn(t, map[string]bool{"chafa": true})

	h := newRunHarness(t, "json")
	err := h.execute(t,
		"--uri=neo4j://example:7687",
		"--password=pw",
		"--show",
		"RETURN 1",
	)
	require.Error(t, err)
	var ce *clierr.CLIError
	assert.True(t, errors.As(err, &ce), "expected *clierr.CLIError, got %T", err)
	assert.False(t, nvlCalled, "nvl-cli must not run when --show refuses non-TTY")
}

// TestRunQuery_ShowWithExplicitViewer verifies that --show-with bypasses
// auto-detection entirely and pipes the rendered PNG to the literal command
// the user supplied. The TTY check still applies — image-protocol bytes in
// a regular pipe make no sense.
func TestRunQuery_ShowWithExplicitViewer(t *testing.T) {
	// commonoutput.StdoutIsTerminal is seeded to true by TestMain
	// (testseam_test.go), but renderImage uses stdoutIsTTYFn — pin it
	// explicitly so this test isn't subject to seam-order drift.
	withStdoutTTY(t, true)
	commonoutput.StdoutIsTerminal = func(io.Writer) bool { return true }

	r := newSeamRouter()
	r.resp["EXPLAIN RETURN 1"] = makeExplainResponse(neo4j.QueryTypeReadOnly)
	r.resp["RETURN 1"] = makeQueryResponse(
		[]string{"n"},
		[][]any{{makeNode("4:abc:1", []string{"X"}, nil)}},
	)
	r.install(t)
	withNvlCliRunner(t, nil)
	viewerCalls := withViewerRunner(t, nil)

	h := newRunHarness(t, "json")
	err := h.execute(t,
		"--uri=neo4j://example:7687",
		"--password=pw",
		"--show-with", "chafa -s 80x40",
		"RETURN 1",
	)
	require.NoError(t, err)
	require.Len(t, *viewerCalls, 1)
	assert.Equal(t, []string{"chafa", "-s", "80x40"}, (*viewerCalls)[0].Argv)
	assert.Equal(t, stubPNG, (*viewerCalls)[0].PNG)
	assert.Contains(t, h.stderr.String(), "(piped to viewer)")
}

// TestRunQuery_OutputImageMissingDir surfaces a usage error when the parent
// directory doesn't exist. The PNG must not be written and no viewer is
// invoked.
func TestRunQuery_OutputImageMissingDir(t *testing.T) {
	r := newSeamRouter()
	r.resp["EXPLAIN RETURN 1"] = makeExplainResponse(neo4j.QueryTypeReadOnly)
	r.resp["RETURN 1"] = makeQueryResponse([]string{"n"}, [][]any{{int64(1)}})
	r.install(t)
	withNvlCliRunner(t, nil)

	h := newRunHarness(t, "json")
	err := h.execute(t,
		"--uri=neo4j://example:7687",
		"--password=pw",
		"--output-image=/does/not/exist/out.png",
		"RETURN 1",
	)
	require.Error(t, err)
	var ce *clierr.CLIError
	assert.True(t, errors.As(err, &ce))
}
