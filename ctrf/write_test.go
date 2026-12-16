package ctrf

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// encodeReference writes report the way Write did before it streamed the tests.
func encodeReference(t *testing.T, report *Report, pretty bool) []byte {
	t.Helper()

	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	if pretty {
		encoder.SetIndent("", "  ")
	}
	require.NoError(t, encoder.Encode(report))

	return buf.Bytes()
}

func fullTest(i int) *TestResult {
	return &TestResult{
		AttemptID: fmt.Sprintf("attempt-%d", i), TestID: "ctrf:go:v1:abc", ExecutionID: "exec",
		Name: fmt.Sprintf("TestX%d/case_[%d]", i, i), Status: TestFailed, Duration: 12, Start: 1, Stop: 13,
		Suite:   []string{"example.com/m/p", "sub"},
		Message: "line <1> & \"quoted\"\n\ttabbed ] [ } {\n", Trace: "trace", RawStatus: "fail",
		Tags: []string{"a", "b"}, Type: "unit", Filepath: "p/p_test.go", Retries: 1, Flaky: true,
		Parameters: map[string]any{"tests": []any{}, "nested": map[string]any{"k": []int{1, 2}}},
		Steps:      []any{"one", map[string]any{"two": 2}},
		RetryAttempts: []RetryAttempt{{
			AttemptID: "a1", Attempt: 1, Status: TestFailed, Duration: 5, Message: "first",
			Stdout: []string{"out"}, Stderr: []string{"err"}, Start: 1, Stop: 6, Extra: []any{},
		}},
		Extra: map[string]any{"unicode": "héllo   ✓"},
	}
}

func TestWriteMatchesEncoder(t *testing.T) {
	stamp := time.Date(2026, 12, 1, 0, 0, 0, 123, time.UTC)
	for _, tc := range []struct {
		name  string
		build func() *Report
	}{
		{"no tests", func() *Report { return NewReport("gotest", nil) }},
		{"one minimal test", func() *Report {
			r := NewReport("gotest", nil)
			r.Results.Tests = []*TestResult{{Name: "TestOne", Status: TestPassed}}
			r.Results.Summary.Tests, r.Results.Summary.Passed = 1, 1

			return r
		}},
		{"full report", func() *Report {
			r := NewReport("gotest", &Environment{
				AppName: "app", BuildNumber: "release-42", OSPlatform: "linux",
				Extra: map[string]any{"tests": []any{}, "matrix": "ubuntu-latest"},
			})
			r.RunID = "run"
			r.Timestamp = stamp
			r.Extra = map[string]any{"tests": []any{"[", "]"}}
			r.Results.Extra = map[string]any{"buildOutput": []any{map[string]any{"Output": "x [ ] <y>"}}}
			r.Results.Summary.Extra = map[string]any{"tests": []any{}}
			for i := 0; i < 5; i++ {
				r.Results.Tests = append(r.Results.Tests, fullTest(i))
			}
			r.Results.Summary.Tests, r.Results.Summary.Failed = 5, 5

			return r
		}},
		{"numeric build number", func() *Report {
			r := NewReport("gotest", &Environment{BuildNumber: "100"})
			r.Results.Tests = []*TestResult{fullTest(0)}
			r.Results.Summary.Tests, r.Results.Summary.Failed = 1, 1

			return r
		}},
	} {
		for _, pretty := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/pretty=%t", tc.name, pretty), func(t *testing.T) {
				report := tc.build()
				want := encodeReference(t, report, pretty)

				var got bytes.Buffer
				require.NoError(t, report.Write(&got, pretty))
				require.Equal(t, string(want), got.String())
			})
		}
	}
}

func TestWriteLeavesReportUnchanged(t *testing.T) {
	report := NewReport("gotest", nil)
	report.Results.Tests = []*TestResult{{Name: "TestOne", Status: TestPassed}}
	report.Results.Summary.Tests, report.Results.Summary.Passed = 1, 1
	tests := report.Results.Tests

	require.NoError(t, report.Write(&bytes.Buffer{}, true))
	require.Equal(t, tests, report.Results.Tests)
	require.Equal(t, "TestOne", report.Results.Tests[0].Name)
}
