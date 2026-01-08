package rust

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/matzehuels/stacktower/pkg/dag"
	"github.com/matzehuels/stacktower/pkg/deps"
)

// isWorkspaceRoot checks if this Cargo.toml is a workspace root (has [workspace] with members).
func isWorkspaceRoot(cargo *cargoFile) bool {
	return len(cargo.Workspace.Members) > 0 && cargo.Package.Name == ""
}

// parseWorkspace parses a workspace root Cargo.toml by finding and parsing all member crates.
func (c *CargoToml) parseWorkspace(path string, cargo *cargoFile, opts deps.Options) (*deps.ManifestResult, error) {
	wsDir := filepath.Dir(path)

	// Build workspace info from this root
	wsInfo := &workspaceInfo{
		rootDir:      wsDir,
		pathDeps:     make(map[string]string),
		externalDeps: make(map[string]bool),
	}
	for name, spec := range cargo.Workspace.Dependencies {
		switch v := spec.(type) {
		case map[string]any:
			if p, ok := v["path"].(string); ok {
				wsInfo.pathDeps[name] = p
			} else {
				wsInfo.externalDeps[name] = true
			}
		default:
			wsInfo.externalDeps[name] = true
		}
	}

	// Find all member crates by expanding glob patterns
	memberPaths, err := expandWorkspaceMembers(wsDir, cargo.Workspace.Members)
	if err != nil {
		return nil, err
	}

	// Create the unified graph with a virtual workspace root
	merged := dag.New(nil)
	_ = merged.AddNode(dag.Node{ID: projectRoot, Meta: dag.Metadata{"virtual": true}})

	// Track visited crates to avoid cycles
	visited := make(map[string]bool)

	// First pass: add all workspace members as direct children of __project__
	memberCrates := make(map[string]string) // crateName -> cargoToml path
	for _, memberDir := range memberPaths {
		cargoToml := filepath.Join(memberDir, "Cargo.toml")

		data, err := os.ReadFile(cargoToml)
		if err != nil {
			opts.Logger("failed to read member crate %s: %v", memberDir, err)
			continue
		}

		var memberCargo cargoFile
		if err := toml.Unmarshal(data, &memberCargo); err != nil {
			opts.Logger("failed to parse member crate %s: %v", memberDir, err)
			continue
		}

		// Skip if this is also a workspace (nested workspaces)
		if isWorkspaceRoot(&memberCargo) {
			continue
		}

		crateName := memberCargo.Package.Name
		if crateName == "" {
			continue
		}

		memberCrates[crateName] = cargoToml

		// Add this crate as a workspace member
		meta := dag.Metadata{"local": true}
		if v := (&memberCargo).resolveVersion(cargoToml); v != "" {
			meta["version"] = v
		}
		_ = merged.AddNode(dag.Node{ID: crateName, Meta: meta})
		_ = merged.AddEdge(dag.Edge{From: projectRoot, To: crateName})
	}

	// Second pass: resolve dependencies for each member
	for crateName, cargoToml := range memberCrates {
		if visited[cargoToml] {
			continue
		}
		visited[cargoToml] = true

		data, _ := os.ReadFile(cargoToml) // Already validated in first pass
		var memberCargo cargoFile
		_ = toml.Unmarshal(data, &memberCargo)

		memberDeps := extractCargoDeps(memberCargo, opts.IncludeDevDeps)
		c.resolveRecursive(context.Background(), crateName, cargoToml, memberDeps, wsInfo, visited, merged, opts)
	}

	return &deps.ManifestResult{
		Graph:              merged,
		Type:               c.Type(),
		IncludesTransitive: c.resolver != nil,
		RootPackage:        "", // workspace has no single root package
	}, nil
}

// expandWorkspaceMembers expands glob patterns in workspace members to actual directories.
func expandWorkspaceMembers(wsDir string, members []string) ([]string, error) {
	var result []string
	seen := make(map[string]bool)

	for _, pattern := range members {
		// Handle glob patterns like "crates/*"
		fullPattern := filepath.Join(wsDir, pattern)

		matches, err := filepath.Glob(fullPattern)
		if err != nil {
			return nil, err
		}

		// If no glob chars, treat as literal path
		if len(matches) == 0 && !strings.ContainsAny(pattern, "*?[") {
			matches = []string{fullPattern}
		}

		for _, match := range matches {
			// Verify it's a directory with a Cargo.toml
			cargoPath := filepath.Join(match, "Cargo.toml")
			if _, err := os.Stat(cargoPath); err == nil {
				if !seen[match] {
					seen[match] = true
					result = append(result, match)
				}
			}
		}
	}

	return result, nil
}

const projectRoot = "__project__"

// CargoToml parses Cargo.toml files. It extracts direct, dev, and build
// dependencies.
type CargoToml struct {
	resolver deps.Resolver
}

func (c *CargoToml) Type() string              { return "Cargo.toml" }
func (c *CargoToml) IncludesTransitive() bool  { return c.resolver != nil }
func (c *CargoToml) Supports(name string) bool { return strings.EqualFold(name, "cargo.toml") }

func (c *CargoToml) Parse(path string, opts deps.Options) (*deps.ManifestResult, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var cargo cargoFile
	if err := toml.Unmarshal(data, &cargo); err != nil {
		return nil, err
	}

	// Check if this is a workspace root - if so, parse all members
	if isWorkspaceRoot(&cargo) {
		return c.parseWorkspace(path, &cargo, opts)
	}

	directDeps := extractCargoDeps(cargo, opts.IncludeDevDeps)

	// Find workspace info for resolving workspace dependencies
	wsInfo := findWorkspaceInfo(path)

	var g *dag.DAG
	// Always resolve local workspace deps; use crates.io resolver if available
	g, err = c.resolve(context.Background(), path, directDeps, wsInfo, opts)
	if err != nil {
		return nil, err
	}

	rootPackage := cargo.Package.Name
	if rootPackage != "" {
		if root, ok := g.Node(projectRoot); ok {
			root.Meta["version"] = cargo.resolveVersion(path)
		}
	}

	return &deps.ManifestResult{
		Graph:              g,
		Type:               c.Type(),
		IncludesTransitive: c.resolver != nil,
		RootPackage:        rootPackage,
	}, nil
}

func (c *CargoToml) resolve(ctx context.Context, cratePath string, deps []depInfo, wsInfo *workspaceInfo, opts deps.Options) (*dag.DAG, error) {
	merged := dag.New(nil)
	_ = merged.AddNode(dag.Node{ID: projectRoot, Meta: dag.Metadata{"virtual": true}})

	// Track visited local crates to avoid cycles
	visited := make(map[string]bool)

	c.resolveRecursive(ctx, projectRoot, cratePath, deps, wsInfo, visited, merged, opts)

	return merged, nil
}

func (c *CargoToml) resolveRecursive(ctx context.Context, parentID, cratePath string, deps []depInfo, wsInfo *workspaceInfo, visited map[string]bool, merged *dag.DAG, opts deps.Options) {
	crateDir := filepath.Dir(cratePath)

	for _, dep := range deps {
		// Determine if this is a local path dependency
		var localPath string

		if dep.path != "" {
			// Inline path dependency
			localPath = filepath.Join(crateDir, dep.path)
		} else if dep.isWorkspace && wsInfo != nil {
			// Workspace dependency - check if it has a path in workspace.dependencies
			if relPath, ok := wsInfo.pathDeps[dep.name]; ok {
				localPath = filepath.Join(wsInfo.rootDir, relPath)
			}
		}

		if localPath != "" {
			// This is a local/workspace path dependency
			cargoToml := filepath.Join(localPath, "Cargo.toml")

			// Check if already visited to avoid cycles
			if visited[cargoToml] {
				_ = merged.AddEdge(dag.Edge{From: parentID, To: dep.name})
				continue
			}
			visited[cargoToml] = true

			// Parse the local crate
			data, err := os.ReadFile(cargoToml)
			if err != nil {
				opts.Logger("failed to read local crate %s: %v", dep.name, err)
				_ = merged.AddNode(dag.Node{ID: dep.name, Meta: dag.Metadata{"local": true}})
				_ = merged.AddEdge(dag.Edge{From: parentID, To: dep.name})
				continue
			}

			var cargo cargoFile
			if err := toml.Unmarshal(data, &cargo); err != nil {
				opts.Logger("failed to parse local crate %s: %v", dep.name, err)
				_ = merged.AddNode(dag.Node{ID: dep.name, Meta: dag.Metadata{"local": true}})
				_ = merged.AddEdge(dag.Edge{From: parentID, To: dep.name})
				continue
			}

			// Add node for this local crate
			meta := dag.Metadata{"local": true}
			if v := (&cargo).resolveVersion(cargoToml); v != "" {
				meta["version"] = v
			}
			_ = merged.AddNode(dag.Node{ID: dep.name, Meta: meta})
			_ = merged.AddEdge(dag.Edge{From: parentID, To: dep.name})

			// Recursively resolve this crate's dependencies
			localDeps := extractCargoDeps(cargo, opts.IncludeDevDeps)
			c.resolveRecursive(ctx, dep.name, cargoToml, localDeps, wsInfo, visited, merged, opts)
		} else {
			// External crates.io dependency
			if c.resolver != nil {
				g, err := c.resolver.Resolve(ctx, dep.name, opts)
				if err != nil {
					opts.Logger("resolve failed: %s: %v", dep.name, err)
					_ = merged.AddNode(dag.Node{ID: dep.name})
					_ = merged.AddEdge(dag.Edge{From: parentID, To: dep.name})
					continue
				}
				for _, n := range g.Nodes() {
					_ = merged.AddNode(dag.Node{ID: n.ID, Meta: n.Meta})
				}
				for _, e := range g.Edges() {
					_ = merged.AddEdge(dag.Edge{From: e.From, To: e.To})
				}
				_ = merged.AddEdge(dag.Edge{From: parentID, To: dep.name})
			} else {
				// No resolver - just add the node
				_ = merged.AddNode(dag.Node{ID: dep.name})
				_ = merged.AddEdge(dag.Edge{From: parentID, To: dep.name})
			}
		}
	}
}

// depKind indicates the type of dependency in Cargo.toml.
type depKind int

const (
	depKindNormal depKind = iota // [dependencies]
	depKindDev                   // [dev-dependencies]
	depKindBuild                 // [build-dependencies]
)

// depInfo holds information about a dependency.
type depInfo struct {
	name        string
	kind        depKind
	isWorkspace bool   // true if declared as `dep.workspace = true`
	path        string // non-empty if declared with inline path
}

func extractCargoDeps(cargo cargoFile, includeDevDeps bool) []depInfo {
	var deps []depInfo

	extractFrom := func(m map[string]any, kind depKind) {
		for name, spec := range m {
			info := depInfo{name: name, kind: kind}
			switch v := spec.(type) {
			case map[string]any:
				if ws, ok := v["workspace"].(bool); ok && ws {
					info.isWorkspace = true
				}
				if p, ok := v["path"].(string); ok {
					info.path = p
				}
			}
			deps = append(deps, info)
		}
	}

	// Always include normal dependencies
	extractFrom(cargo.Dependencies, depKindNormal)

	// Only include dev/build dependencies if requested
	if includeDevDeps {
		extractFrom(cargo.DevDependencies, depKindDev)
		extractFrom(cargo.BuildDependencies, depKindBuild)
	}

	return deps
}

type cargoFile struct {
	Package           cargoPackage   `toml:"package"`
	Workspace         cargoWorkspace `toml:"workspace"`
	Dependencies      map[string]any `toml:"dependencies"`
	DevDependencies   map[string]any `toml:"dev-dependencies"`
	BuildDependencies map[string]any `toml:"build-dependencies"`
}

type cargoPackage struct {
	Name    string `toml:"name"`
	Version any    `toml:"version"` // can be string or { workspace = true }
}

type cargoWorkspace struct {
	Members      []string          `toml:"members"`
	Package      cargoWorkspacePkg `toml:"package"`
	Dependencies map[string]any    `toml:"dependencies"`
}

type cargoWorkspacePkg struct {
	Version string `toml:"version"`
}

// workspaceInfo holds parsed workspace root information.
type workspaceInfo struct {
	rootDir      string
	pathDeps     map[string]string // package name -> relative path from workspace root
	externalDeps map[string]bool   // package names that are external (crates.io)
}

// findWorkspaceInfo locates the workspace root and parses [workspace.dependencies].
func findWorkspaceInfo(path string) *workspaceInfo {
	dir := filepath.Dir(path)
	for {
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent

		cargoPath := filepath.Join(dir, "Cargo.toml")
		data, err := os.ReadFile(cargoPath)
		if err != nil {
			continue
		}

		var ws cargoFile
		if err := toml.Unmarshal(data, &ws); err != nil {
			continue
		}

		if len(ws.Workspace.Members) > 0 {
			info := &workspaceInfo{
				rootDir:      dir,
				pathDeps:     make(map[string]string),
				externalDeps: make(map[string]bool),
			}

			for name, spec := range ws.Workspace.Dependencies {
				switch v := spec.(type) {
				case map[string]any:
					if p, ok := v["path"].(string); ok {
						info.pathDeps[name] = p
					} else {
						info.externalDeps[name] = true
					}
				default:
					// Simple version string like `anyhow = "1.0"`
					info.externalDeps[name] = true
				}
			}
			return info
		}
	}
	return nil
}

// resolveVersion returns the package version, resolving workspace inheritance if needed.
// path is the path to the Cargo.toml being parsed.
func (c *cargoFile) resolveVersion(path string) string {
	switch v := c.Package.Version.(type) {
	case string:
		return v
	case map[string]any:
		// Check for { workspace = true }
		if ws, ok := v["workspace"].(bool); ok && ws {
			return findWorkspaceVersion(path)
		}
	}
	return ""
}

// findWorkspaceVersion walks up the directory tree to find a workspace root
// Cargo.toml and returns the version from [workspace.package].
func findWorkspaceVersion(path string) string {
	dir := filepath.Dir(path)
	for {
		parent := filepath.Dir(dir)
		if parent == dir {
			// Reached filesystem root
			break
		}
		dir = parent

		cargoPath := filepath.Join(dir, "Cargo.toml")
		data, err := os.ReadFile(cargoPath)
		if err != nil {
			continue
		}

		var ws cargoFile
		if err := toml.Unmarshal(data, &ws); err != nil {
			continue
		}

		// Check if this is a workspace root (has [workspace] section with members)
		if len(ws.Workspace.Members) > 0 && ws.Workspace.Package.Version != "" {
			return ws.Workspace.Package.Version
		}
	}
	return ""
}
