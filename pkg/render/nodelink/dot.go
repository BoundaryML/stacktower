package nodelink

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/goccy/go-graphviz"

	"github.com/matzehuels/stacktower/pkg/dag"
	"github.com/matzehuels/stacktower/pkg/render"
)

// Orderer computes optimal node ordering within rows to minimize edge crossings.
// This interface matches the tower/ordering.Orderer interface.
type Orderer interface {
	OrderRows(g *dag.DAG) map[int][]string
}

// Options configures node-link diagram rendering.
type Options struct {
	// Detailed includes row numbers and metadata in node labels.
	// When false, only the node ID is shown.
	Detailed bool

	// Orderer specifies an algorithm to compute optimal node ordering within rows
	// to minimize edge crossings. If nil, uses Graphviz's default ordering.
	// Use ordering.Barycentric{} for fast heuristic or ordering.OptimalSearch{}
	// for exact solution.
	Orderer Orderer
}

// ToDOT converts a DAG to Graphviz DOT format for node-link visualization.
// The resulting DOT string can be rendered using [RenderSVG], [RenderPDF], or [RenderPNG].
//
// Subdivider nodes (created by [dag/transform.Subdivide]) are rendered with dashed
// outlines and grey fill to distinguish them from regular nodes.
//
// When opts.Orderer is provided, nodes are grouped into rank subgraphs and ordered
// using the specified algorithm to minimize edge crossings.
func ToDOT(g *dag.DAG, opts Options) string {
	var buf bytes.Buffer
	buf.WriteString("digraph G {\n")
	buf.WriteString("  rankdir=TB;\n")
	buf.WriteString("  bgcolor=\"transparent\";\n")
	buf.WriteString("  node [shape=box, style=\"rounded,filled\", fillcolor=white, fontsize=24, margin=\"0.2,0.1\"];\n")
	buf.WriteString("  edge [arrowhead=normal, arrowsize=1.2, color=\"#555555\"];\n")
	buf.WriteString("  ranksep=0.5;\n")
	buf.WriteString("  nodesep=0.3;\n")

	// Use ordering=in when we have computed ordering, so Graphviz respects our node order
	if opts.Orderer != nil {
		buf.WriteString("  ordering=in;\n")
	} else {
		buf.WriteString("  ordering=out;\n")
	}
	buf.WriteString("\n")

	if opts.Orderer != nil {
		// Use computed ordering with rank subgraphs for crossing minimization
		writeOrderedNodes(&buf, g, opts)
	} else {
		// Default: sort by ID for deterministic output
		writeDefaultNodes(&buf, g, opts)
	}

	buf.WriteString("\n")

	// Sort edges for deterministic output
	edges := g.Edges()
	slices.SortFunc(edges, func(a, b dag.Edge) int {
		if c := strings.Compare(a.From, b.From); c != 0 {
			return c
		}
		return strings.Compare(a.To, b.To)
	})

	for _, e := range edges {
		fmt.Fprintf(&buf, "  %q -> %q;\n", e.From, e.To)
	}

	buf.WriteString("}\n")
	return buf.String()
}

// writeDefaultNodes writes nodes sorted alphabetically by ID.
func writeDefaultNodes(buf *bytes.Buffer, g *dag.DAG, opts Options) {
	nodes := g.Nodes()
	slices.SortFunc(nodes, func(a, b *dag.Node) int {
		return strings.Compare(a.ID, b.ID)
	})

	for _, n := range nodes {
		label := fmtLabel(*n, opts.Detailed)
		attrs := fmtAttrs(*n, label)
		fmt.Fprintf(buf, "  %q [%s];\n", n.ID, strings.Join(attrs, ", "))
	}
}

// writeOrderedNodes writes nodes grouped by row with computed ordering.
// Uses rank=same subgraphs to enforce row structure and outputs nodes
// in the computed order within each row to minimize crossings.
func writeOrderedNodes(buf *bytes.Buffer, g *dag.DAG, opts Options) {
	// Compute optimal ordering
	ordering := opts.Orderer.OrderRows(g)

	// Build a node lookup for attributes
	nodeMap := make(map[string]*dag.Node)
	for _, n := range g.Nodes() {
		nodeMap[n.ID] = n
	}

	// Get rows in order (top to bottom)
	rows := g.RowIDs()

	for _, row := range rows {
		nodeIDs := ordering[row]
		if len(nodeIDs) == 0 {
			continue
		}

		// Create a rank=same subgraph to enforce all nodes in this row at the same level
		fmt.Fprintf(buf, "  subgraph row_%d {\n", row)
		buf.WriteString("    rank=same;\n")

		// Output nodes in the computed order
		for _, id := range nodeIDs {
			n := nodeMap[id]
			if n == nil {
				continue
			}
			label := fmtLabel(*n, opts.Detailed)
			attrs := fmtAttrs(*n, label)
			fmt.Fprintf(buf, "    %q [%s];\n", n.ID, strings.Join(attrs, ", "))
		}

		buf.WriteString("  }\n")
	}
}

func fmtLabel(n dag.Node, detailed bool) string {
	if !detailed {
		return n.ID
	}

	parts := []string{fmt.Sprintf("row: %d", n.Row)}
	for _, k := range slices.Sorted(maps.Keys(n.Meta)) {
		parts = append(parts, fmt.Sprintf("%s: %v", k, n.Meta[k]))
	}

	return n.ID + "\n" + strings.Join(parts, "\n")
}

func fmtAttrs(n dag.Node, label string) []string {
	attrs := []string{fmt.Sprintf("label=%q", label)}
	if n.IsSubdivider() {
		attrs = append(attrs, "style=\"rounded,filled,dashed\"", "fillcolor=lightgrey", "fontcolor=black")
	} else if n.Meta["local"] == true || n.Meta["virtual"] == true {
		// Color local nodes by BAML tag pattern
		tag, isTest := extractBAMLTag(n.ID)
		color := tagColor(tag)
		if isTest {
			// Semi-transparent for test nodes
			attrs = append(attrs, fmt.Sprintf("fillcolor=\"%s80\"", color)) // 50% alpha via hex
			attrs = append(attrs, "style=\"rounded,filled,dashed\"")
		} else {
			attrs = append(attrs, fmt.Sprintf("fillcolor=\"%s\"", color))
		}
	}
	return attrs
}

// extractBAMLTag extracts a tag from BAML node naming patterns:
//   - *_test/*_tests → returns "test", isTest=true
//   - baml_[tag]_[name] → returns [tag], isTest=false
//   - baml_[name] → returns [name] as its own unique tag, isTest=false
//   - other → returns the full ID as its tag
func extractBAMLTag(id string) (tag string, isTest bool) {
	// Check for test pattern first
	if strings.HasSuffix(id, "_test") || strings.HasSuffix(id, "_tests") {
		return "test", true
	}

	// Check for baml_ prefix
	if strings.HasPrefix(id, "baml_") {
		remainder := strings.TrimPrefix(id, "baml_")
		parts := strings.SplitN(remainder, "_", 2)
		if len(parts) == 2 {
			// baml_[tag]_[name] → return tag
			return parts[0], false
		}
		// baml_[name] → name is its own unique tag
		return remainder, false
	}

	// Non-BAML nodes use full ID as tag
	return id, false
}

// tagPalette is a curated set of distinct, pleasing colors for tags.
// Colors are assigned by hashing the tag name for consistency.
var tagPalette = []string{
	"#7EB5E3", // Light blue
	"#82C99A", // Mint green
	"#F4A460", // Sandy orange
	"#DDA0DD", // Plum
	"#87CEEB", // Sky blue
	"#98D8C8", // Seafoam
	"#FFB6C1", // Light pink
	"#FFDAB9", // Peach
	"#B8D4E3", // Powder blue
	"#E6D5F2", // Lavender
	"#FFF3CD", // Cream yellow
	"#D4EDDA", // Pale green
	"#F8D7DA", // Rose
	"#D1ECF1", // Ice blue
	"#FFEEBA", // Goldenrod light
	"#C3E6CB", // Sage
	"#F5C6CB", // Salmon pink
	"#BEE5EB", // Aqua
}

// tagColor returns a consistent color for a given tag by hashing.
func tagColor(tag string) string {
	// Special case: test nodes get grey
	if tag == "test" {
		return "#A0A0A0"
	}
	// Hash tag to pick a consistent color
	h := 0
	for _, c := range tag {
		h = h*31 + int(c)
	}
	if h < 0 {
		h = -h
	}
	return tagPalette[h%len(tagPalette)]
}

// RenderSVG renders a DOT graph to SVG using Graphviz.
// Returns the SVG bytes ready for display or further conversion with [render.ToPDF] or [render.ToPNG].
func RenderSVG(dot string) ([]byte, error) {
	ctx := context.Background()
	gv, err := graphviz.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("init graphviz: %w", err)
	}
	defer gv.Close()

	g, err := graphviz.ParseBytes([]byte(dot))
	if err != nil {
		return nil, fmt.Errorf("parse DOT: %w", err)
	}
	defer g.Close()

	var buf bytes.Buffer
	if err := gv.Render(ctx, g, graphviz.SVG, &buf); err != nil {
		return nil, fmt.Errorf("render: %w", err)
	}
	return normalizeViewBox(buf.Bytes()), nil
}

var (
	svgTagRe  = regexp.MustCompile(`<svg[^>]*>`)
	viewBoxRe = regexp.MustCompile(`viewBox="([0-9.]+)\s+([0-9.]+)\s+([0-9.]+)\s+([0-9.]+)"`)
)

func normalizeViewBox(svg []byte) []byte {
	match := viewBoxRe.FindSubmatch(svg)
	if match == nil {
		return svg
	}

	w, _ := strconv.ParseFloat(string(match[3]), 64)
	h, _ := strconv.ParseFloat(string(match[4]), 64)
	if w == 0 || h == 0 {
		return svg
	}

	newSvg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %.2f %.2f" width="%.0f" height="%.0f">`,
		w, h, w, h)

	return svgTagRe.ReplaceAll(svg, []byte(newSvg))
}

// RenderPDF renders a DOT graph as PDF via SVG conversion.
// This is a convenience wrapper around [RenderSVG] and [render.ToPDF].
//
// Requires librsvg: brew install librsvg (macOS), apt install librsvg2-bin (Linux).
func RenderPDF(dot string) ([]byte, error) {
	svg, err := RenderSVG(dot)
	if err != nil {
		return nil, err
	}
	return render.ToPDF(svg)
}

// RenderPNG renders a DOT graph as PNG via SVG conversion.
// This is a convenience wrapper around [RenderSVG] and [render.ToPNG].
//
// A scale of 2.0 produces a 2x resolution image suitable for high-DPI displays.
//
// Requires librsvg: brew install librsvg (macOS), apt install librsvg2-bin (Linux).
func RenderPNG(dot string, scale float64) ([]byte, error) {
	svg, err := RenderSVG(dot)
	if err != nil {
		return nil, err
	}
	return render.ToPNG(svg, scale)
}
