package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExecute(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir() // auto-cleanup when the test tears down

	t.Run("with no flags", func(t *testing.T) {
		t.Run("should error because no output file is provided", func(t *testing.T) {
			ctx := freshContext(nil, nil)

			err := execute(ctx)
			require.Error(t, err)
			require.ErrorContains(t, err, "no such file")
		})

		t.Run("should write an empty report when no report data is provided", func(t *testing.T) {
			ctx := freshContext(nil, nil)
			output := filepath.Join(tempDir, "test-report-ko.json")
			ctx.outputFile = output

			err := execute(ctx)
			require.NoError(t, err)
		})

		t.Run("should parse go test json data", func(t *testing.T) {
			fixture, err := os.Open(filepath.Join("testdata", "test.json"))
			require.NoError(t, err)
			defer func() {
				_ = fixture.Close()
			}()

			var stdout bytes.Buffer
			ctx := freshContext(&stdout, fixture)
			output := filepath.Join(tempDir, "test-report-ok.json")
			ctx.outputFile = output

			err = execute(ctx)
			require.NoError(t, err)
			require.FileExists(t, output)

			t.Run("stdout should contain some go test output", func(t *testing.T) {
				require.Contains(t, stdout.String(), "=== RUN   TestExecute")
			})

			t.Run("report file should be valid JSON", func(t *testing.T) {
				buf, err := os.ReadFile(output)
				require.NoError(t, err)

				jazon := make(map[string]any)
				require.NoError(t, json.Unmarshal(buf, &jazon))
				require.Contains(t, jazon, "reportFormat")
			})
		})
	})

	t.Run("with appName flag", func(t *testing.T) {
		t.Run("should parse go test json data", func(t *testing.T) {
			fixture, err := os.Open(filepath.Join("testdata", "test.json"))
			require.NoError(t, err)
			defer func() {
				_ = fixture.Close()
			}()
			output := filepath.Join(tempDir, "test-report-app.json")

			ctx := freshContext(nil, fixture)
			ctx.appName = "my-app"
			ctx.outputFile = output

			err = execute(ctx)
			require.NoError(t, err)
			require.FileExists(t, output)

			t.Run("report file should be valid JSON", func(t *testing.T) {
				buf, err := os.ReadFile(output)
				require.NoError(t, err)

				jazon := make(map[string]any)
				require.NoError(t, json.Unmarshal(buf, &jazon))
				raw, ok := jazon["results"]
				require.True(t, ok)
				results, ok := raw.(map[string]any)
				require.True(t, ok)
				raw, ok = results["environment"]
				require.True(t, ok)
				environment, ok := raw.(map[string]any)
				require.True(t, ok)
				raw, ok = environment["appName"]
				require.True(t, ok)
				appName, ok := raw.(string)
				require.True(t, ok)
				require.Equal(t, "my-app", appName)
			})
		})
	})

	t.Run("with verbose flag", func(t *testing.T) {
		t.Run("should parse go test json data", func(t *testing.T) {
			fixture, err := os.Open(filepath.Join("testdata", "test.json"))
			require.NoError(t, err)
			defer func() {
				_ = fixture.Close()
			}()
			output := filepath.Join(tempDir, "test-report-verbose.json")

			ctx := freshContext(nil, fixture)
			ctx.verbose = true
			ctx.outputFile = output

			subjectOutput := captureFixtureOutput(t, func() { err = execute(ctx) })
			require.Contains(t, subjectOutput, "=== RUN   TestExecute")
			require.NoError(t, err)
			require.FileExists(t, output)

			t.Run("report file should be valid JSON, without environment", func(t *testing.T) {
				buf, err := os.ReadFile(output)
				require.NoError(t, err)

				jazon := make(map[string]any)
				require.NoError(t, json.Unmarshal(buf, &jazon))
				raw, ok := jazon["results"]
				require.True(t, ok)
				results, ok := raw.(map[string]any)
				require.True(t, ok)
				_, ok = results["environment"]
				require.False(t, ok)
			})
		})
	})
}

func freshContext(writer io.Writer, reader io.Reader) *commandContext {
	if reader == nil {
		reader = os.Stdin
	}
	if writer == nil {
		writer = new(bytes.Buffer)
	}

	return &commandContext{
		writer:    writer,
		reader:    reader,
		errWriter: new(bytes.Buffer),
	}
}

func TestBuildNumber(t *testing.T) {
	for _, value := range []string{"0", "100", "-1"} {
		ctx := freshContext(nil, nil)
		ctx.buildNumber = value
		env := ctrfEnvFromFlags(ctx)
		data, err := json.Marshal(env)
		require.NoError(t, err)
		require.Contains(t, string(data), `"buildNumber":`+value)
	}
	for _, value := range []string{"build-1", "1.5", "9223372036854775808"} {
		ctx := freshContext(nil, nil)
		ctx.buildNumber = value
		env := ctrfEnvFromFlags(ctx)
		data, err := json.Marshal(env)
		require.NoError(t, err)
		require.JSONEq(t, `{"extra":{"buildNumber":"`+value+`"}}`, string(data))
	}
}

// captureFixtureOutput keeps verbose subject logs out of the Go test protocol.
// In particular, Go 1.19 otherwise mistakes fixture === RUN lines for real tests.
// Calls must stay serial with other process-stdout captures in this package.
func captureFixtureOutput(t *testing.T, run func()) string {
	t.Helper()
	output, err := os.CreateTemp(t.TempDir(), "subject-stdout-")
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stdout
	os.Stdout = output
	defer func() { os.Stdout = original; _ = output.Close() }()
	run()
	if _, err := output.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(output)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestExecuteQuiet(t *testing.T) {
	const stream = `{"Time":"2026-12-01T00:00:00Z","Action":"run","Package":"p","Test":"TestOne"}
{"Time":"2026-12-01T00:00:00Z","Action":"output","Package":"p","Test":"TestOne","Output":"=== RUN   TestOne\n"}
{"Time":"2026-12-01T00:00:01Z","Action":"pass","Package":"p","Test":"TestOne","Elapsed":1}
`
	for _, quiet := range []bool{false, true} {
		var stdout bytes.Buffer
		ctx := freshContext(&stdout, bytes.NewBufferString(stream))
		ctx.outputFile = filepath.Join(t.TempDir(), "report.json")
		ctx.quiet = quiet

		require.NoError(t, execute(ctx))
		require.FileExists(t, ctx.outputFile)
		if quiet {
			require.Empty(t, stdout.String())

			continue
		}
		require.Equal(t,
			"go-ctrf-json-reporter: successfully written ctrf json to "+ctx.outputFile+"\n=== RUN   TestOne\n",
			stdout.String(),
		)
	}
}
