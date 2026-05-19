// Copyright (c) "Neo4j"
// Neo4j Sweden AB [http://neo4j.com]

//go:build smoke

package query

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNvlCli_Smoke shells out to the real `nvl-cli` binary with a hand-rolled
// NVL payload and asserts a non-empty PNG comes back. The build tag and the
// env-var guard mean this test does NOT run as part of `go test ./...` /
// `make test` — it only fires under:
//
//	NVL_CLI_SMOKE=1 go test -tags=smoke -run TestNvlCli_Smoke ./neo4j-cli/query/...
//
// The belt-and-braces check on exec.LookPath skips the test cleanly when
// nvl-cli is not installed, even if someone enables the build tag locally.
func TestNvlCli_Smoke(t *testing.T) {
	if os.Getenv("NVL_CLI_SMOKE") != "1" {
		t.Skip("set NVL_CLI_SMOKE=1 to run the live nvl-cli smoke test")
	}
	if _, err := exec.LookPath("nvl-cli"); err != nil {
		t.Skipf("nvl-cli not on PATH: %v", err)
	}

	payload := NVLGraphPayload{
		Nodes: []NVLNode{
			{ID: "1", Labels: []string{"Person"}, Properties: map[string]any{"name": "Alice"}},
			{ID: "2", Labels: []string{"Person"}, Properties: map[string]any{"name": "Bob"}},
		},
		Relationships: []NVLRelationship{
			{ID: "r1", Type: "KNOWS", From: "1", To: "2", Properties: map[string]any{}},
		},
	}
	body, err := json.Marshal(payload)
	require.NoError(t, err)

	got, err := runNvlCli(context.Background(), body)
	require.NoError(t, err)
	require.NotEmpty(t, got)

	// PNG magic bytes — \x89 P N G \r \n \x1a \n.
	require.GreaterOrEqual(t, len(got), 8)
	assert.Equal(t, []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}, got[:8])
	// A real rendered PNG is comfortably > 1KB for any non-empty graph.
	assert.Greater(t, len(got), 1024, "rendered PNG is suspiciously small")
}
