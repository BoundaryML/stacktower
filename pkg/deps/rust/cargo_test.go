package rust

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/matzehuels/stacktower/pkg/dag"
	"github.com/matzehuels/stacktower/pkg/deps"
)

func TestCargoToml_Supports(t *testing.T) {
	parser := &CargoToml{}

	tests := []struct {
		filename string
		want     bool
	}{
		{"Cargo.toml", true},
		{"cargo.toml", true},
		{"CARGO.TOML", true},
		{"package.json", false},
	}

	for _, tt := range tests {
		t.Run(tt.filename, func(t *testing.T) {
			if got := parser.Supports(tt.filename); got != tt.want {
				t.Errorf("Supports(%q) = %v, want %v", tt.filename, got, tt.want)
			}
		})
	}
}

func TestCargoToml_Parse(t *testing.T) {
	dir := t.TempDir()
	cargoFile := filepath.Join(dir, "Cargo.toml")
	content := `[package]
name = "my-crate"
version = "0.1.0"

[dependencies]
serde = "1.0"
tokio = { version = "1.0", features = ["full"] }

[dev-dependencies]
pretty_assertions = "1.0"
`

	if err := os.WriteFile(cargoFile, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	parser := &CargoToml{}

	// Default: only production dependencies (no dev-dependencies)
	result, err := parser.Parse(cargoFile, deps.Options{})
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	g := result.Graph.(*dag.DAG)

	// Should have 3 nodes: __project__, serde, tokio (no pretty_assertions)
	if got := g.NodeCount(); got != 3 {
		t.Errorf("NodeCount = %d, want 3 (dev deps excluded by default)", got)
	}

	for _, dep := range []string{"serde", "tokio"} {
		if _, ok := g.Node(dep); !ok {
			t.Errorf("expected node %q not found", dep)
		}
	}

	// pretty_assertions should NOT be included by default
	if _, ok := g.Node("pretty_assertions"); ok {
		t.Error("pretty_assertions should not be included by default (it's a dev dep)")
	}

	if result.RootPackage != "my-crate" {
		t.Errorf("RootPackage = %q, want %q", result.RootPackage, "my-crate")
	}

	// Verify version metadata is on the root node
	if root, ok := g.Node("__project__"); ok {
		if root.Meta["version"] != "0.1.0" {
			t.Errorf("root node version = %v, want 0.1.0", root.Meta["version"])
		}
	} else {
		t.Error("__project__ node not found")
	}
}

func TestCargoToml_ParseWithDevDeps(t *testing.T) {
	dir := t.TempDir()
	cargoFile := filepath.Join(dir, "Cargo.toml")
	content := `[package]
name = "my-crate"
version = "0.1.0"

[dependencies]
serde = "1.0"

[dev-dependencies]
pretty_assertions = "1.0"

[build-dependencies]
cc = "1.0"
`

	if err := os.WriteFile(cargoFile, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	parser := &CargoToml{}

	// With IncludeDevDeps: should include all dependencies
	result, err := parser.Parse(cargoFile, deps.Options{IncludeDevDeps: true})
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	g := result.Graph.(*dag.DAG)

	// Should have 4 nodes: __project__, serde, pretty_assertions, cc
	if got := g.NodeCount(); got != 4 {
		t.Errorf("NodeCount = %d, want 4 (with dev deps)", got)
	}

	for _, dep := range []string{"serde", "pretty_assertions", "cc"} {
		if _, ok := g.Node(dep); !ok {
			t.Errorf("expected node %q not found", dep)
		}
	}
}

func TestCargoToml_Type(t *testing.T) {
	parser := &CargoToml{}
	if got := parser.Type(); got != "Cargo.toml" {
		t.Errorf("Type() = %q, want %q", got, "Cargo.toml")
	}
}

func TestCargoToml_IncludesTransitive(t *testing.T) {
	parser := &CargoToml{}
	if parser.IncludesTransitive() {
		t.Error("IncludesTransitive() = true, want false (no resolver)")
	}
}

func TestCargoToml_WorkspaceInheritance(t *testing.T) {
	// Create a workspace structure:
	// workspace/
	//   Cargo.toml (workspace root)
	//   crates/
	//     my-crate/
	//       Cargo.toml (member with version = { workspace = true })
	dir := t.TempDir()

	// Create workspace root Cargo.toml
	workspaceRoot := filepath.Join(dir, "Cargo.toml")
	workspaceContent := `[workspace]
members = ["crates/*"]
resolver = "2"

[workspace.package]
version = "1.2.3"
edition = "2021"
`
	if err := os.WriteFile(workspaceRoot, []byte(workspaceContent), 0644); err != nil {
		t.Fatal(err)
	}

	// Create crate directory structure
	crateDir := filepath.Join(dir, "crates", "my-crate")
	if err := os.MkdirAll(crateDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Create member crate Cargo.toml with workspace inheritance
	memberCargo := filepath.Join(crateDir, "Cargo.toml")
	memberContent := `[package]
name = "my-crate"
version = { workspace = true }
edition = { workspace = true }

[dependencies]
serde = "1.0"
`
	if err := os.WriteFile(memberCargo, []byte(memberContent), 0644); err != nil {
		t.Fatal(err)
	}

	parser := &CargoToml{}
	result, err := parser.Parse(memberCargo, deps.Options{})
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	g := result.Graph.(*dag.DAG)

	if result.RootPackage != "my-crate" {
		t.Errorf("RootPackage = %q, want %q", result.RootPackage, "my-crate")
	}

	// Verify version metadata is resolved from workspace root
	if root, ok := g.Node("__project__"); ok {
		if root.Meta["version"] != "1.2.3" {
			t.Errorf("root node version = %v, want 1.2.3 (from workspace)", root.Meta["version"])
		}
	} else {
		t.Error("__project__ node not found")
	}
}

func TestCargoToml_WorkspaceRoot(t *testing.T) {
	// Create a workspace structure:
	// workspace/
	//   Cargo.toml (workspace root with members)
	//   crates/
	//     app/Cargo.toml
	//     lib/Cargo.toml
	dir := t.TempDir()

	// Create workspace root Cargo.toml (no [package], just [workspace])
	workspaceRoot := filepath.Join(dir, "Cargo.toml")
	workspaceContent := `[workspace]
members = ["crates/*"]
resolver = "2"

[workspace.package]
version = "1.0.0"

[workspace.dependencies]
my-lib = { path = "crates/lib" }
serde = "1.0"
`
	if err := os.WriteFile(workspaceRoot, []byte(workspaceContent), 0644); err != nil {
		t.Fatal(err)
	}

	// Create app crate
	appDir := filepath.Join(dir, "crates", "app")
	if err := os.MkdirAll(appDir, 0755); err != nil {
		t.Fatal(err)
	}
	appCargo := filepath.Join(appDir, "Cargo.toml")
	appContent := `[package]
name = "my-app"
version = { workspace = true }

[dependencies]
my-lib.workspace = true
`
	if err := os.WriteFile(appCargo, []byte(appContent), 0644); err != nil {
		t.Fatal(err)
	}

	// Create lib crate
	libDir := filepath.Join(dir, "crates", "lib")
	if err := os.MkdirAll(libDir, 0755); err != nil {
		t.Fatal(err)
	}
	libCargo := filepath.Join(libDir, "Cargo.toml")
	libContent := `[package]
name = "my-lib"
version = { workspace = true }

[dependencies]
serde.workspace = true
`
	if err := os.WriteFile(libCargo, []byte(libContent), 0644); err != nil {
		t.Fatal(err)
	}

	parser := &CargoToml{}
	result, err := parser.Parse(workspaceRoot, deps.Options{})
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	g := result.Graph.(*dag.DAG)

	// Should have: __project__, my-app, my-lib, serde
	if got := g.NodeCount(); got != 4 {
		t.Errorf("NodeCount = %d, want 4", got)
	}

	// Verify both workspace members are found
	for _, name := range []string{"my-app", "my-lib"} {
		if n, ok := g.Node(name); ok {
			if n.Meta["local"] != true {
				t.Errorf("%s should be marked as local", name)
			}
		} else {
			t.Errorf("expected workspace member %q not found", name)
		}
	}

	// Verify edges from workspace root to members
	edges := g.Edges()
	foundRootToApp := false
	foundRootToLib := false
	for _, e := range edges {
		if e.From == "__project__" && e.To == "my-app" {
			foundRootToApp = true
		}
		if e.From == "__project__" && e.To == "my-lib" {
			foundRootToLib = true
		}
	}
	if !foundRootToApp {
		t.Error("expected edge from __project__ to my-app")
	}
	if !foundRootToLib {
		t.Error("expected edge from __project__ to my-lib")
	}
}

func TestCargoToml_WorkspaceDependencies(t *testing.T) {
	// Create a workspace with local path dependencies:
	// workspace/
	//   Cargo.toml (workspace root with [workspace.dependencies])
	//   crates/
	//     app/Cargo.toml (depends on lib via workspace)
	//     lib/Cargo.toml (local library)
	dir := t.TempDir()

	// Create workspace root Cargo.toml
	workspaceRoot := filepath.Join(dir, "Cargo.toml")
	workspaceContent := `[workspace]
members = ["crates/*"]
resolver = "2"

[workspace.package]
version = "2.0.0"

[workspace.dependencies]
my-lib = { path = "crates/lib" }
serde = "1.0"
`
	if err := os.WriteFile(workspaceRoot, []byte(workspaceContent), 0644); err != nil {
		t.Fatal(err)
	}

	// Create app crate
	appDir := filepath.Join(dir, "crates", "app")
	if err := os.MkdirAll(appDir, 0755); err != nil {
		t.Fatal(err)
	}
	appCargo := filepath.Join(appDir, "Cargo.toml")
	appContent := `[package]
name = "my-app"
version = { workspace = true }

[dependencies]
my-lib.workspace = true
`
	if err := os.WriteFile(appCargo, []byte(appContent), 0644); err != nil {
		t.Fatal(err)
	}

	// Create lib crate
	libDir := filepath.Join(dir, "crates", "lib")
	if err := os.MkdirAll(libDir, 0755); err != nil {
		t.Fatal(err)
	}
	libCargo := filepath.Join(libDir, "Cargo.toml")
	libContent := `[package]
name = "my-lib"
version = { workspace = true }

[dependencies]
serde.workspace = true
`
	if err := os.WriteFile(libCargo, []byte(libContent), 0644); err != nil {
		t.Fatal(err)
	}

	parser := &CargoToml{}
	result, err := parser.Parse(appCargo, deps.Options{})
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	g := result.Graph.(*dag.DAG)

	// Verify local library is found
	if lib, ok := g.Node("my-lib"); ok {
		if lib.Meta["local"] != true {
			t.Errorf("my-lib should be marked as local")
		}
		if lib.Meta["version"] != "2.0.0" {
			t.Errorf("my-lib version = %v, want 2.0.0", lib.Meta["version"])
		}
	} else {
		t.Error("my-lib node not found")
	}

	// Verify edge from app to lib
	edges := g.Edges()
	foundAppToLib := false
	foundLibToSerde := false
	for _, e := range edges {
		if e.From == "__project__" && e.To == "my-lib" {
			foundAppToLib = true
		}
		if e.From == "my-lib" && e.To == "serde" {
			foundLibToSerde = true
		}
	}
	if !foundAppToLib {
		t.Error("expected edge from __project__ to my-lib")
	}
	if !foundLibToSerde {
		t.Error("expected edge from my-lib to serde (transitive local dep)")
	}
}
