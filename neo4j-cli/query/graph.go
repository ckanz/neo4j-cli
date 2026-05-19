// Copyright (c) "Neo4j"
// Neo4j Sweden AB [http://neo4j.com]

package query

import (
	"sort"

	"github.com/neo4j/neo4j-go-driver/v6/neo4j"
)

// NVLNode is the node shape consumed by `nvl-cli` over stdin. Field names
// match the NVL (Neo4j Visualization Library) graph payload spec exactly —
// renaming any JSON tag here will silently produce a degenerate graph.
type NVLNode struct {
	ID         string         `json:"id"`
	Labels     []string       `json:"labels"`
	Properties map[string]any `json:"properties"`
}

// NVLRelationship mirrors NVL's relationship shape. The endpoint field
// names are `from` / `to` — these come straight from NVL's Relationship
// TypeScript interface (@neo4j-nvl/base graph-element.d.ts). The upstream
// nvl-cli README documents `startNodeId` / `endNodeId`, but the live NVL
// runtime reads `.from` / `.to` and throws "Node with id undefined" if
// fed the README shape. The live smoke test (render_image_smoke_test.go)
// exercises this end-to-end and is the regression gate against any future
// rename here.
type NVLRelationship struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`
	From       string         `json:"from"`
	To         string         `json:"to"`
	Properties map[string]any `json:"properties"`
}

// NVLGraphPayload is the top-level JSON object piped to `nvl-cli`. The two
// slices are deterministically ordered (sorted by ElementId) so repeated
// renders of the same logical graph produce byte-identical inputs to the
// downstream rendering pipeline.
type NVLGraphPayload struct {
	Nodes         []NVLNode         `json:"nodes"`
	Relationships []NVLRelationship `json:"relationships"`
}

// mapResultToNVLGraph walks the tabular result, extracting every
// neo4j.Node / neo4j.Relationship / neo4j.Path value it can reach (directly,
// or nested inside lists and maps). Scalar columns (strings, numbers, bools)
// are ignored. Entities are de-duplicated by ElementId so the same node
// appearing across many rows is rendered once.
func mapResultToNVLGraph(res *queryResult) NVLGraphPayload {
	if res == nil {
		return NVLGraphPayload{Nodes: []NVLNode{}, Relationships: []NVLRelationship{}}
	}
	nodes := make(map[string]NVLNode)
	rels := make(map[string]NVLRelationship)
	for _, row := range res.Rows {
		for _, v := range row {
			collectGraphEntities(v, nodes, rels)
		}
	}
	return assembleGraphPayload(nodes, rels)
}

// collectGraphEntities is the recursive type-switch used by the mapper. It
// handles the three graph types directly and recurses through lists and
// maps so that result shapes like `RETURN collect(path)` or
// `RETURN {n: node, r: rel}` work without special-casing at the caller.
func collectGraphEntities(v any, nodes map[string]NVLNode, rels map[string]NVLRelationship) {
	switch val := v.(type) {
	case neo4j.Node:
		nodes[val.ElementId] = NVLNode{
			ID:         val.ElementId,
			Labels:     val.Labels,
			Properties: val.Props,
		}
	case neo4j.Relationship:
		rels[val.ElementId] = NVLRelationship{
			ID:         val.ElementId,
			Type:       val.Type,
			From:       val.StartElementId,
			To:         val.EndElementId,
			Properties: val.Props,
		}
	case neo4j.Path:
		for _, n := range val.Nodes {
			collectGraphEntities(n, nodes, rels)
		}
		for _, r := range val.Relationships {
			collectGraphEntities(r, nodes, rels)
		}
	case []any:
		for _, e := range val {
			collectGraphEntities(e, nodes, rels)
		}
	case map[string]any:
		for _, e := range val {
			collectGraphEntities(e, nodes, rels)
		}
	default:
		// Scalar / unknown — not a graph entity, ignored.
	}
}

// assembleGraphPayload collects the de-duplicated maps into deterministically
// ordered slices. The "deterministic" part matters for tests (golden JSON
// comparisons) and for downstream caching: the same logical graph always
// produces the same bytes regardless of result-row order.
func assembleGraphPayload(nodes map[string]NVLNode, rels map[string]NVLRelationship) NVLGraphPayload {
	out := NVLGraphPayload{
		Nodes:         make([]NVLNode, 0, len(nodes)),
		Relationships: make([]NVLRelationship, 0, len(rels)),
	}
	for _, n := range nodes {
		out.Nodes = append(out.Nodes, n)
	}
	for _, r := range rels {
		out.Relationships = append(out.Relationships, r)
	}
	sort.Slice(out.Nodes, func(i, j int) bool { return out.Nodes[i].ID < out.Nodes[j].ID })
	sort.Slice(out.Relationships, func(i, j int) bool { return out.Relationships[i].ID < out.Relationships[j].ID })
	return out
}
