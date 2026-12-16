package reporter

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// writeTree creates files under root, with slash-separated relative paths.
func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()

	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
}

func TestSourceIndexResolve(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"go.mod": "// root of the tree\nmodule \"example.com/m\" // quoted\n\ngo 1.22\n",
		"a/a_test.go": "package a\n\nfunc TestNew(t *testing.T) {}\nfunc TestFoo(t *testing.T) {}\n" +
			"func FuzzParse(f *testing.F) {}\nfunc ExampleNew() {}\n",
		"b/b_test.go": "package b\n\nfunc TestNew(t *testing.T) {}\nfunc TestFooBar(t *testing.T) {}\n" +
			"// TestNewer is only mentioned here.\nvar s = \"func TestQuoted(\"\n",
		"b/b_ext_test.go":      "package b_test\n\nfunc TestExternal(t *testing.T) {}\n",
		"b/z_test.go":          "package b\n\nfunc TestNew(t *testing.T) {}\n",
		"nested/go.mod":        "module example.com/m/nested\n",
		"nested/n/n_test.go":   "package n\n\nfunc TestNested(t *testing.T) {}\n",
		"testdata/go.mod":      "module example.com/ignored\n",
		"testdata/x/x_test.go": "package x\n\nfunc TestIgnored(t *testing.T) {}\n",
		"vendor/v/go.mod":      "module example.com/vendored\n",
		".hidden/go.mod":       "module example.com/hidden\n",
		"_skip/go.mod":         "module example.com/skip\n",
		"crlf/crlf_test.go":    "package crlf\r\n\r\nfunc TestCRLF(t *testing.T) {}\r\n",
	})

	index := newSourceIndex(root)
	for _, tc := range []struct {
		pkg, name, want string
	}{
		{"example.com/m/a", "TestNew", "a/a_test.go"},
		{"example.com/m/b", "TestNew", "b/b_test.go"}, // same name in two packages, and twice in b
		{"example.com/m/a", "TestFoo", "a/a_test.go"},
		{"example.com/m/b", "TestFooBar", "b/b_test.go"}, // not claimed by TestFoo in a
		{"example.com/m/a", "TestFoo/case_1", "a/a_test.go"},
		{"example.com/m/a", "FuzzParse/seed#0", "a/a_test.go"},
		{"example.com/m/a", "ExampleNew", "a/a_test.go"},
		{"example.com/m/b", "TestExternal", "b/b_ext_test.go"},
		{"example.com/m/b", "TestNewer", ""},  // mentioned in a comment only
		{"example.com/m/b", "TestQuoted", ""}, // inside a string only
		{"example.com/m/a", "TestMissing", ""},
		{"example.com/m/nested/n", "TestNested", "nested/n/n_test.go"}, // nested module wins
		{"example.com/m/crlf", "TestCRLF", "crlf/crlf_test.go"},
		{"example.com/ignored/x", "TestIgnored", ""},
		{"example.com/other", "TestNew", ""},
	} {
		t.Run(tc.pkg+"/"+tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, index.resolve(tc.pkg, tc.name))
		})
	}
}

func TestSourceIndexEnclosingModule(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"go.mod":            "module example.com/m\n",
		"sub/pkg/p_test.go": "package pkg\n\nfunc TestInSub(t *testing.T) {}\n",
		"other/o_test.go":   "package other\n\nfunc TestOutside(t *testing.T) {}\n",
	})

	index := newSourceIndex(filepath.Join(root, "sub"))
	require.Equal(t, "pkg/p_test.go", index.resolve("example.com/m/sub/pkg", "TestInSub"))
	require.Empty(t, index.resolve("example.com/m/other", "TestOutside")) // outside the root
}

func TestSourceIndexWithoutModule(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"p/p_test.go": "package p\n\nfunc TestNoModule(t *testing.T) {}\n",
	})

	index := newSourceIndex(filepath.Join(root, "p"))
	require.Empty(t, index.resolve("example.com/p", "TestNoModule"))
}
