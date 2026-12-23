package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ctrf-io/go-ctrf-json-reporter/ctrf"
	"github.com/stretchr/testify/require"
)

const cellPattern = `^unit\.report\.(?P<osPlatform>.+)-(?P<osRelease>[^-]+)\.json$`

func passingStream(test string) string {
	return `{"Time":"2026-12-01T00:00:00Z","Action":"run","Package":"p","Test":"` + test + `"}
{"Time":"2026-12-01T00:00:01Z","Action":"pass","Package":"p","Test":"` + test + `","Elapsed":1}
`
}

func failingStream(test string) string {
	return `{"Time":"2026-12-01T00:00:00Z","Action":"run","Package":"p","Test":"` + test + `"}
{"Time":"2026-12-01T00:00:01Z","Action":"fail","Package":"p","Test":"` + test + `","Elapsed":1}
`
}

// writeFiles creates files under root, with slash-separated relative paths, and returns root.
func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()

	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}

	return root
}

// chdir changes the working directory until the end of the test. t.Chdir needs go1.24.
func chdir(t *testing.T, dir string) {
	t.Helper()

	previous, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(dir))
	t.Cleanup(func() { require.NoError(t, os.Chdir(previous)) })
}

func TestFileMatcher(t *testing.T) {
	matcher, err := newFileMatcher(cellPattern+`|(?P<goVersion>go\d+)`, false)
	require.NoError(t, err)
	require.Equal(t, []string{"osPlatform", "osRelease", "goVersion"}, matcher.groups)

	values, ok := matcher.match("reports/x/unit.report.windows-latest-1.24.json")
	require.True(t, ok)
	require.Equal(t, map[string]string{"osPlatform": "windows-latest", "osRelease": "1.24"}, values)

	_, ok = matcher.match("reports/ctrf_report_ubuntu_stable.json")
	require.False(t, ok)

	_, err = newFileMatcher(`(?P<goVersion>go\d+)`, true)
	require.ErrorContains(t, err, "unknown groups goVersion")

	_, err = newFileMatcher(`(`, false)
	require.ErrorContains(t, err, "invalid -match")

	all, err := newFileMatcher("", false)
	require.NoError(t, err)
	_, ok = all.match("a/b.json")
	require.True(t, ok)
	_, ok = all.match("a/b.txt")
	require.False(t, ok)
}

func TestOutputTemplate(t *testing.T) {
	matcher, err := newFileMatcher(cellPattern, false)
	require.NoError(t, err)

	tmpl, err := newOutputTemplate("out/ctrf_{osPlatform}_{osRelease}_{input}.json", matcher)
	require.NoError(t, err)
	require.Equal(t,
		"out/ctrf_ubuntu-latest_stable_unit.report.ubuntu-latest-stable.json",
		tmpl.render("r/unit.report.ubuntu-latest-stable.json", map[string]string{"osPlatform": "ubuntu-latest", "osRelease": "stable"}),
	)

	_, err = newOutputTemplate("out/{osVersion}.json", matcher)
	require.ErrorContains(t, err, "{osVersion}")
}

func TestPlanConversions(t *testing.T) {
	root := writeFiles(t, map[string]string{
		"reports/unit.report.windows-latest-stable/unit.report.windows-latest-stable.json": passingStream("TestA"),
		"reports/unit.report.ubuntu-latest-stable/unit.report.ubuntu-latest-stable.json":   passingStream("TestA"),
		"reports/unit.report.ubuntu-latest-stable/notes.txt":                               "ignored",
		"reports/ctrf_report_ubuntu-latest_stable.json":                                    "{}",
	})
	reports := filepath.Join(root, "reports")
	matcher, err := newFileMatcher(cellPattern, false)
	require.NoError(t, err)

	t.Run("walks directories in lexical order", func(t *testing.T) {
		tmpl, err := newOutputTemplate(filepath.Join(root, "out_{osPlatform}_{osRelease}.json"), matcher)
		require.NoError(t, err)
		conversions, skipped, err := planConversions([]string{reports}, matcher, tmpl)
		require.NoError(t, err)
		require.Empty(t, skipped) // files met while walking are not reported
		require.Len(t, conversions, 2)
		require.Equal(t, filepath.Join(root, "out_ubuntu-latest_stable.json"), conversions[0].output)
		require.Equal(t, filepath.Join(root, "out_windows-latest_stable.json"), conversions[1].output)
	})

	t.Run("skips named files that do not match", func(t *testing.T) {
		tmpl, err := newOutputTemplate(filepath.Join(root, "out_{osPlatform}_{osRelease}.json"), matcher)
		require.NoError(t, err)
		previous := filepath.Join(reports, "ctrf_report_ubuntu-latest_stable.json")
		conversions, skipped, err := planConversions([]string{previous, reports}, matcher, tmpl)
		require.NoError(t, err)
		require.Equal(t, []string{previous}, skipped)
		require.Len(t, conversions, 2)
	})

	t.Run("rejects two inputs with one output", func(t *testing.T) {
		tmpl, err := newOutputTemplate(filepath.Join(root, "out_{osRelease}.json"), matcher)
		require.NoError(t, err)
		_, _, err = planConversions([]string{reports}, matcher, tmpl)
		require.ErrorContains(t, err, "merging reports is not supported, add a placeholder to -output")
	})

	t.Run("rejects an output that is an input", func(t *testing.T) {
		tmpl, err := newOutputTemplate(filepath.Join(reports, "unit.report.{osPlatform}-{osRelease}", "unit.report.{osPlatform}-{osRelease}.json"), matcher)
		require.NoError(t, err)
		_, _, err = planConversions([]string{reports}, matcher, tmpl)
		require.ErrorContains(t, err, "is also an input")
	})

	t.Run("rejects an output that is an input under another path", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{"in/a.json": passingStream("TestA")})
		all, err := newFileMatcher("", false)
		require.NoError(t, err)
		chdir(t, dir)

		outputs := []string{filepath.Join(dir, "in", "{input}.json")}
		if err := os.Symlink("in", "link"); err == nil { // may need privileges on Windows
			outputs = append(outputs, filepath.Join("link", "{input}.json"))
		}
		for _, output := range outputs {
			tmpl, err := newOutputTemplate(output, all)
			require.NoError(t, err)
			_, _, err = planConversions([]string{filepath.Join("in", "a.json")}, all, tmpl)
			require.ErrorContains(t, err, "is also an input")
		}
	})

	t.Run("converts once an input given by relative and absolute paths", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{"a.json": passingStream("TestA")})
		all, err := newFileMatcher("", false)
		require.NoError(t, err)
		chdir(t, dir)

		tmpl, err := newOutputTemplate("out_{input}.json", all)
		require.NoError(t, err)
		conversions, _, err := planConversions([]string{"a.json", filepath.Join(dir, "a.json")}, all, tmpl)
		require.NoError(t, err)
		require.Len(t, conversions, 1)
	})

	t.Run("walks a directory given as a symbolic link", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{"real/a.json": passingStream("TestA")})
		link := filepath.Join(dir, "link")
		if err := os.Symlink("real", link); err != nil {
			t.Skipf("cannot create a symbolic link: %v", err) // may need privileges on Windows
		}
		all, err := newFileMatcher("", false)
		require.NoError(t, err)
		tmpl, err := newOutputTemplate(filepath.Join(dir, "out_{input}.json"), all)
		require.NoError(t, err)

		// the link and its target hold the same input
		conversions, _, err := planConversions([]string{link, filepath.Join(dir, "real")}, all, tmpl)
		require.NoError(t, err)
		require.Len(t, conversions, 1)
		require.Equal(t, "a.json", filepath.Base(conversions[0].input))
	})

	t.Run("selects only .json files in directories", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{"linux.json": passingStream("TestA"), "linux.txt": passingStream("TestB")})
		loose, err := newFileMatcher(`(?P<osPlatform>linux)`, false)
		require.NoError(t, err)
		tmpl, err := newOutputTemplate(filepath.Join(dir, "out_{input}.json"), loose)
		require.NoError(t, err)

		conversions, _, err := planConversions([]string{dir}, loose, tmpl)
		require.NoError(t, err)
		require.Len(t, conversions, 1)
		require.Equal(t, filepath.Join(dir, "linux.json"), conversions[0].input)

		// -match alone selects a file named by an argument
		conversions, _, err = planConversions([]string{filepath.Join(dir, "linux.txt")}, loose, tmpl)
		require.NoError(t, err)
		require.Len(t, conversions, 1)
	})

	t.Run("fails when nothing matches", func(t *testing.T) {
		other, err := newFileMatcher(`^nothing$`, false)
		require.NoError(t, err)
		tmpl, err := newOutputTemplate("x.json", other)
		require.NoError(t, err)
		_, _, err = planConversions([]string{reports}, other, tmpl)
		require.ErrorContains(t, err, "no input file matches")
	})
}

func TestEnvironmentAndIdentity(t *testing.T) {
	matcher, err := newFileMatcher(`(?P<osPlatform>[^-]+)-(?P<goVersion>[^-]+)-(?P<runId>\d+)`, false)
	require.NoError(t, err)
	values, ok := matcher.match("linux-go124-42")
	require.True(t, ok)

	cmd := freshContext(nil, nil)
	cmd.appName, cmd.oSPlatform = "app", "from-flag"

	env := environmentFor(cmd, values)
	require.Equal(t, "app", env.AppName)
	require.Equal(t, "linux", env.OSPlatform) // the group wins over the flag
	require.Equal(t, map[string]any{"goVersion": "go124"}, env.Extra)

	identity := identityFor(cmd, values, matcher)
	require.Equal(t, "42", identity.RunID)
	require.Equal(t, "linux-go124", identity.ShardID) // runId is not part of the shard

	cmd.shardID = "explicit"
	require.Equal(t, "explicit", identityFor(cmd, values, matcher).ShardID)

	require.Nil(t, environmentFor(freshContext(nil, nil), map[string]string{}))
}

func TestExecuteInputs(t *testing.T) {
	root := writeFiles(t, map[string]string{
		"reports/a/unit.report.ubuntu-latest-stable.json":  passingStream("TestA"),
		"reports/b/unit.report.windows-latest-stable.json": failingStream("TestB"),
		"reports/c/unit.report.macos-latest-stable.json":   "not json",
	})

	var stdout, stderr bytes.Buffer
	cmd := freshContext(&stdout, nil)
	cmd.errWriter = &stderr
	cmd.args = []string{filepath.Join(root, "reports")}
	cmd.match = cellPattern
	cmd.outputFile = filepath.Join(root, "ctrf_{osPlatform}_{osRelease}.json")
	cmd.appName = "app"
	cmd.runID = "run-1"

	err := executeInputs(cmd)
	require.ErrorContains(t, err, "1 of 3 inputs could not be converted")
	require.Contains(t, stderr.String(), "unit.report.macos-latest-stable.json: error parsing test results")
	require.Contains(t, stdout.String(), "-> "+filepath.Join(root, "ctrf_ubuntu-latest_stable.json")+": 1 tests, 1 passed, 0 failed")
	require.Contains(t, stdout.String(), "ctrf_windows-latest_stable.json: 1 tests, 0 passed, 1 failed")

	data, err := os.ReadFile(filepath.Join(root, "ctrf_windows-latest_stable.json"))
	require.NoError(t, err)
	var report ctrf.Report
	require.NoError(t, json.Unmarshal(data, &report))
	require.Equal(t, "run-1", report.RunID)
	require.Equal(t, "app", report.Results.Environment.AppName)
	require.Equal(t, "windows-latest", report.Results.Environment.OSPlatform)
	require.Equal(t, "stable", report.Results.Environment.OSRelease)
	require.Equal(t, "windows-latest-stable", report.Results.Environment.ShardID)

	t.Run("a missing input does not stop the others", func(t *testing.T) {
		dir := writeFiles(t, map[string]string{"a.json": passingStream("TestA")})
		var stdout, stderr bytes.Buffer
		cmd := freshContext(&stdout, nil)
		cmd.errWriter = &stderr
		cmd.args = []string{filepath.Join(dir, "missing.json"), filepath.Join(dir, "a.json")}
		cmd.outputFile = filepath.Join(dir, "out_{input}.json")

		require.EqualError(t, executeInputs(cmd), "1 of 2 inputs could not be converted")
		require.Contains(t, stderr.String(), "missing.json")
		require.FileExists(t, filepath.Join(dir, "out_a.json"))
	})

	t.Run("quiet prints nothing", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		cmd.writer, cmd.errWriter, cmd.quiet = &stdout, &stderr, true
		require.Error(t, executeInputs(cmd))
		require.Empty(t, stdout.String())
		require.Empty(t, stderr.String())
	})

	t.Run("failed tests fail the build", func(t *testing.T) {
		cmd.args = []string{filepath.Join(root, "reports", "a"), filepath.Join(root, "reports", "b")}
		require.EqualError(t, executeInputs(cmd), "build failed")

		cmd.args = []string{filepath.Join(root, "reports", "a")}
		require.NoError(t, executeInputs(cmd))
	})
}

func TestAliasedOutputs(t *testing.T) {
	symlink := func(t *testing.T, target, link string) {
		t.Helper()
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("cannot create a symbolic link: %v", err) // may need privileges on Windows
		}
	}
	const linux, windows = "linux", "windows"

	for _, test := range []struct {
		name    string
		output  string
		setup   func(t *testing.T)
		aliased bool
	}{
		{
			name:   "linked directories, new file",
			output: "out/{input}/report.json",
			setup: func(t *testing.T) {
				t.Helper()
				require.NoError(t, os.Mkdir("out/shared", 0o755))
				symlink(t, "shared", "out/"+linux)
				symlink(t, "shared", "out/"+windows)
			},
			aliased: true,
		},
		{
			name:   "hard-linked files",
			output: "out/{input}.json",
			setup: func(t *testing.T) {
				t.Helper()
				require.NoError(t, os.WriteFile("out/linux.json", nil, 0o600))
				if err := os.Link("out/linux.json", "out/windows.json"); err != nil {
					t.Skipf("cannot create a hard link: %v", err)
				}
			},
			aliased: true,
		},
		{
			name:   "links to one missing file",
			output: "out/{input}.json",
			setup: func(t *testing.T) {
				t.Helper()
				symlink(t, "shared.json", "out/linux.json")
				symlink(t, "../out/shared.json", "out/windows.json")
			},
			aliased: true,
		},
		{
			name:   "link to the other output",
			output: "out/{input}.json",
			setup: func(t *testing.T) {
				t.Helper()
				symlink(t, "windows.json", "out/linux.json")
			},
			aliased: true,
		},
		{
			name:   "separate directories, new files",
			output: "out/{input}/report.json",
			setup: func(t *testing.T) {
				t.Helper()
				require.NoError(t, os.Mkdir("out/"+linux, 0o755))
				require.NoError(t, os.Mkdir("out/"+windows, 0o755))
			},
		},
		{
			name:   "one existing file, one new file",
			output: "out/{input}.json",
			setup: func(t *testing.T) {
				t.Helper()
				require.NoError(t, os.WriteFile("out/linux.json", nil, 0o600))
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			chdir(t, writeFiles(t, map[string]string{
				"in/linux.json":   passingStream("TestA"),
				"in/windows.json": passingStream("TestB"),
			}))
			require.NoError(t, os.Mkdir("out", 0o755))
			test.setup(t)

			cmd := freshContext(new(bytes.Buffer), nil)
			cmd.args = []string{"in"}
			cmd.outputFile = test.output
			err := executeInputs(cmd)
			if !test.aliased {
				require.NoError(t, err)

				return
			}
			require.ErrorContains(t, err, "both write the same file")
		})
	}
}
