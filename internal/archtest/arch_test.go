// Package archtest enforces the module boundary rules from
// docs/architecture.md. It fails the build when a commit violates them.
package archtest

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

const modulePath = "github.com/Andersonlimahw/golang-expert-lemon-boilerplate"

var domainModules = []string{"identity", "payments", "notifications"}

// domainPath reports whether rel is a pure-domain package: a /domain subtree
// of a business module or of internal/shared. rel may be a file path
// (internal/payments/domain/money.go) or an import path whose last segment is
// the domain package itself (internal/payments/domain).
func domainPath(rel string) bool {
	rel = filepath.ToSlash(rel)
	if !strings.HasPrefix(rel, "internal/") {
		return false
	}
	return strings.Contains(rel+"/", "/domain/")
}

func TestDomainPath(t *testing.T) {
	cases := map[string]bool{
		"internal/payments/domain/money.go": true,
		"internal/payments/domain":          true,
		"internal/shared/domain/clock":      true,
		"internal/payments/domainx":         false,
		"internal/payments/application":     false,
		"cmd/payments/domain":               false,
	}
	for rel, want := range cases {
		if got := domainPath(rel); got != want {
			t.Errorf("domainPath(%q) = %t, want %t", rel, got, want)
		}
	}
}

// owningModule returns the business module that owns rel, or "".
func owningModule(rel string) string {
	rel = filepath.ToSlash(rel)
	for _, module := range domainModules {
		if strings.HasPrefix(rel, "internal/"+module+"/") {
			return module
		}
	}
	return ""
}

func TestModuleBoundaries(t *testing.T) {
	root := "../.."
	fileSet := token.NewFileSet()

	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path == root {
				return nil // never skip the root itself; its name is ".."
			}
			name := entry.Name()
			if strings.HasPrefix(name, ".") || name == "vendor" || name == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(fileSet, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		owner := owningModule(rel)

		for _, imported := range file.Imports {
			importPath := strings.Trim(imported.Path.Value, `"`)

			// Rule 1: a domain module must not import another module's
			// internal package.
			if owner != "" && strings.HasPrefix(importPath, modulePath+"/internal/") {
				for _, other := range domainModules {
					if other != owner && strings.HasPrefix(importPath, modulePath+"/internal/"+other+"/") {
						t.Errorf("%s imports another module's internal package %s", rel, importPath)
					}
				}
			}

			// Rule 2: pure domain code imports only the standard library,
			// other pure-domain packages, and shared contracts under
			// internal/shared. Adapters of the same module are rejected.
			if domainPath(rel) {
				if !strings.Contains(importPath, ".") && !strings.HasPrefix(importPath, modulePath) {
					continue // standard library
				}
				if strings.HasPrefix(importPath, modulePath+"/internal/shared/") {
					continue // published shared contracts
				}
				if strings.HasPrefix(importPath, modulePath+"/") && domainPath(strings.TrimPrefix(importPath, modulePath+"/")) {
					continue // another pure-domain package
				}
				t.Errorf("%s is pure domain code and must not import %s", rel, importPath)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk source tree: %v", err)
	}
}
