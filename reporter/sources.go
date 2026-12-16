package reporter

import (
	"bufio"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/ctrf-io/go-ctrf-json-reporter/ctrf"
)

// testDeclaration matches a top-level test, fuzz test or example declared in a _test.go file.
var testDeclaration = regexp.MustCompile(`(?m)^func\s+((?:Test|Fuzz|Example)\w*)\s*\(`)

// sourceIndex finds the _test.go file that declares a test, from the test's package import path.
//
// Paths are relative to the root and use forward slashes on every platform.
// A package outside the root, or outside any module found, resolves to no file.
type sourceIndex struct {
	root    string
	modules []goModule
	tests   map[string]map[string]string // package dir -> top-level test name -> file path
}

// goModule is a module found under the root, or the module enclosing it.
type goModule struct {
	path string
	dir  string
}

// newSourceIndex finds the modules declared under root, and the module that encloses root.
//
// It skips the directories the go command ignores (names starting with "." or "_", and testdata) and vendor.
// An unreadable root gives an index that resolves nothing.
func newSourceIndex(root string) *sourceIndex {
	index := &sourceIndex{tests: make(map[string]map[string]string)}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return index
	}
	index.root = absRoot

	_ = filepath.WalkDir(absRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // an unreadable directory holds no module we can use
		}
		if entry.IsDir() {
			if path != absRoot && ignoredDir(entry.Name()) {
				return filepath.SkipDir
			}

			return nil
		}
		if entry.Name() == "go.mod" {
			index.addModule(filepath.Dir(path))
		}

		return nil
	})

	if !index.hasModuleAt(absRoot) {
		for dir := filepath.Dir(absRoot); ; dir = filepath.Dir(dir) {
			if index.addModule(dir) {
				break
			}
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}

	// The longest module path wins, so a nested module claims its own packages.
	sort.SliceStable(index.modules, func(i, j int) bool {
		return len(index.modules[i].path) > len(index.modules[j].path)
	})

	return index
}

func ignoredDir(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "vendor"
}

// addModule records the module declared by dir/go.mod, and reports whether there was one.
func (s *sourceIndex) addModule(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return false
	}
	path := modulePath(data)
	if path == "" {
		return false
	}
	s.modules = append(s.modules, goModule{path: path, dir: dir})

	return true
}

func (s *sourceIndex) hasModuleAt(dir string) bool {
	for _, module := range s.modules {
		if module.dir == dir {
			return true
		}
	}

	return false
}

// modulePath returns the path of the module directive in a go.mod file, or "" if there is none.
func modulePath(data []byte) string {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := scanner.Text()
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != "module" {
			continue
		}
		if unquoted, err := strconv.Unquote(fields[1]); err == nil {
			return unquoted
		}

		return fields[1]
	}

	return ""
}

// enrich sets the filePath of every result that resolves to a declaring file.
func (s *sourceIndex) enrich(report *ctrf.Report) {
	for _, result := range report.Results.Tests {
		if len(result.Suite) == 0 {
			continue
		}
		if file := s.resolve(result.Suite[0], result.Name); file != "" {
			result.Filepath = file
		}
	}
}

// resolve returns the file declaring the top-level test of name in package pkg, or "".
func (s *sourceIndex) resolve(pkg, name string) string {
	dir := s.packageDir(pkg)
	if dir == "" {
		return ""
	}

	tests, ok := s.tests[dir]
	if !ok {
		tests = s.scanDir(dir)
		s.tests[dir] = tests
	}

	if i := strings.IndexByte(name, '/'); i >= 0 {
		name = name[:i]
	}

	return tests[name]
}

// packageDir maps an import path to its directory, or "" if no module under the root contains it.
func (s *sourceIndex) packageDir(pkg string) string {
	for _, module := range s.modules {
		var dir string
		switch {
		case pkg == module.path:
			dir = module.dir
		case strings.HasPrefix(pkg, module.path+"/"):
			dir = filepath.Join(module.dir, filepath.FromSlash(pkg[len(module.path)+1:]))
		default:
			continue
		}

		rel, err := filepath.Rel(s.root, dir)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return ""
		}

		return rel
	}

	return ""
}

// scanDir reads the _test.go files of dir, relative to the root, and maps each declared test to its file.
//
// Files are read in lexical order, and the first declaration of a name wins.
func (s *sourceIndex) scanDir(dir string) map[string]string {
	tests := make(map[string]string)
	entries, err := os.ReadDir(filepath.Join(s.root, dir))
	if err != nil {
		return tests
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(filepath.Join(s.root, file))
		if err != nil {
			continue
		}
		for _, match := range testDeclaration.FindAllSubmatch(data, -1) {
			name := string(match[1])
			if _, seen := tests[name]; !seen {
				tests[name] = filepath.ToSlash(file)
			}
		}
	}

	return tests
}
