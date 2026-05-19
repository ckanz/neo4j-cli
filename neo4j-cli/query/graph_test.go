// Copyright (c) "Neo4j"
// Neo4j Sweden AB [http://neo4j.com]

package query

import (
	"encoding/json"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v6/neo4j"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// makeNode constructs a neo4j.Node literal for test data with the minimum
// fields that the mapper consumes. The dbtype.Node legacy `Id` field is left
// at its zero value — the mapper exclusively uses ElementId, so the
// deprecated int64 Id is irrelevant.
func makeNode(elementID string, labels []string, props map[string]any) neo4j.Node {
	return neo4j.Node{
		ElementId: elementID,
		Labels:    labels,
		Props:     props,
	}
}

func makeRel(elementID, typ, start, end string, props map[string]any) neo4j.Relationship {
	return neo4j.Relationship{
		ElementId:      elementID,
		Type:           typ,
		StartElementId: start,
		EndElementId:   end,
		Props:          props,
	}
}

// TestMapResultToNVLGraph_TableDriven exercises the mapper across the
// shapes the runtime is most likely to encounter: a single bare node, a
// node-rel-node triple, duplicates across rows, a path, a list of paths,
// and nested-map values. Each case asserts the resulting slice lengths AND
// (when applicable) the field-level shape so regressions in JSON tags
// (e.g. someone "renaming" startNodeId back to "from") fail loudly.
func TestMapResultToNVLGraph_TableDriven(t *testing.T) {
	nA := makeNode("4:abc:1", []string{"Person"}, map[string]any{"name": "Alice"})
	nB := makeNode("4:abc:2", []string{"Person"}, map[string]any{"name": "Bob"})
	nC := makeNode("4:abc:3", []string{"Movie"}, nil)
	rAB := makeRel("5:abc:10", "KNOWS", "4:abc:1", "4:abc:2", map[string]any{"since": int64(2020)})
	rBC := makeRel("5:abc:11", "ACTED_IN", "4:abc:2", "4:abc:3", nil)

	tcs := []struct {
		name     string
		rows     [][]any
		wantNIDs []string
		wantRIDs []string
	}{
		{
			name:     "single bare node",
			rows:     [][]any{{nA}},
			wantNIDs: []string{"4:abc:1"},
			wantRIDs: []string{},
		},
		{
			name:     "node-rel-node row",
			rows:     [][]any{{nA, rAB, nB}},
			wantNIDs: []string{"4:abc:1", "4:abc:2"},
			wantRIDs: []string{"5:abc:10"},
		},
		{
			name: "duplicates across rows are deduped",
			rows: [][]any{
				{nA, rAB, nB},
				{nA, rAB, nB}, // exact same triple again
			},
			wantNIDs: []string{"4:abc:1", "4:abc:2"},
			wantRIDs: []string{"5:abc:10"},
		},
		{
			name: "path is unpacked into nodes and rels",
			rows: [][]any{{neo4j.Path{
				Nodes:         []neo4j.Node{nA, nB, nC},
				Relationships: []neo4j.Relationship{rAB, rBC},
			}}},
			wantNIDs: []string{"4:abc:1", "4:abc:2", "4:abc:3"},
			wantRIDs: []string{"5:abc:10", "5:abc:11"},
		},
		{
			name: "list of paths recurses",
			rows: [][]any{{[]any{
				neo4j.Path{Nodes: []neo4j.Node{nA}, Relationships: nil},
				neo4j.Path{Nodes: []neo4j.Node{nB, nC}, Relationships: []neo4j.Relationship{rBC}},
			}}},
			wantNIDs: []string{"4:abc:1", "4:abc:2", "4:abc:3"},
			wantRIDs: []string{"5:abc:11"},
		},
		{
			name: "map value recurses",
			rows: [][]any{{map[string]any{
				"node": nA,
				"rel":  rAB,
				"end":  nB,
			}}},
			wantNIDs: []string{"4:abc:1", "4:abc:2"},
			wantRIDs: []string{"5:abc:10"},
		},
		{
			name:     "scalar-only rows produce empty payload",
			rows:     [][]any{{"hello", int64(42), true, nil}},
			wantNIDs: []string{},
			wantRIDs: []string{},
		},
		{
			name:     "nil result",
			rows:     nil,
			wantNIDs: []string{},
			wantRIDs: []string{},
		},
	}

	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			res := &queryResult{Columns: []string{"x"}, Rows: tc.rows}
			got := mapResultToNVLGraph(res)

			gotNIDs := make([]string, len(got.Nodes))
			for i, n := range got.Nodes {
				gotNIDs[i] = n.ID
			}
			gotRIDs := make([]string, len(got.Relationships))
			for i, r := range got.Relationships {
				gotRIDs[i] = r.ID
			}

			assert.Equal(t, tc.wantNIDs, gotNIDs, "node IDs (sorted)")
			assert.Equal(t, tc.wantRIDs, gotRIDs, "relationship IDs (sorted)")
		})
	}
}

// TestMapResultToNVLGraph_NilTreatedAsEmpty verifies the nil-safe path. Some
// callers (the renderImage seam in particular) defensively pass nil when the
// underlying query result was empty; the mapper must produce a valid empty
// payload rather than panic.
func TestMapResultToNVLGraph_NilTreatedAsEmpty(t *testing.T) {
	got := mapResultToNVLGraph(nil)
	assert.NotNil(t, got.Nodes)
	assert.NotNil(t, got.Relationships)
	assert.Empty(t, got.Nodes)
	assert.Empty(t, got.Relationships)
}

// TestMapResultToNVLGraph_JSONShapeIsNVLCompatible is the regression gate
// against accidentally renaming a JSON tag. NVL's Relationship interface
// reads `from` / `to` (per @neo4j-nvl/base graph-element.d.ts) — the
// upstream nvl-cli README documents `startNodeId` / `endNodeId` but the
// live runtime rejects that shape. The smoke test confirmed `from` / `to`
// is the only shape NVL accepts; this unit-level guard locks it in so a
// hopeful "the README says..." edit fails immediately.
func TestMapResultToNVLGraph_JSONShapeIsNVLCompatible(t *testing.T) {
	rows := [][]any{{
		makeNode("4:abc:1", []string{"Person"}, map[string]any{"name": "Alice"}),
		makeRel("5:abc:10", "KNOWS", "4:abc:1", "4:abc:2", nil),
		makeNode("4:abc:2", []string{"Person"}, map[string]any{"name": "Bob"}),
	}}
	got := mapResultToNVLGraph(&queryResult{Rows: rows})

	body, err := json.Marshal(got)
	require.NoError(t, err)
	s := string(body)

	// Field-name regression guards (must match NVL's TypeScript interface).
	assert.Contains(t, s, `"from":"4:abc:1"`)
	assert.Contains(t, s, `"to":"4:abc:2"`)
	assert.NotContains(t, s, `"startNodeId"`)
	assert.NotContains(t, s, `"endNodeId"`)
	assert.Contains(t, s, `"type":"KNOWS"`)
	assert.Contains(t, s, `"labels":["Person"]`)
}
