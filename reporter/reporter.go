package reporter

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ctrf-io/go-ctrf-json-reporter/ctrf"
)

type TestEvent struct {
	Time    string
	Action  string
	Package string
	Test    string
	Elapsed float64
	Output  string
}

const (
	ActionBuildOutput = "build-output"
	ActionBuildFail   = "build-fail"
	ActionOutput      = "output"
	ActionRun         = "run"
	ActionPass        = "pass"
	ActionFail        = "fail"
	ActionSkip        = "skip"
)

// legacyBuildOutput accumulates the output of every [ParseTestResults] call, for [GetBuildOutput].
var legacyBuildOutput struct { //nolint:gochecknoglobals // backs the deprecated GetBuildOutput only
	mu    sync.Mutex
	lines []string
}

// ParseTestResults converts a "go test -json" stream into a CTRF report.
//
// It is equivalent to [ParseTestResultsWithOptions] with default identity.
func ParseTestResults(r io.Reader, verbose bool, env *ctrf.Environment) (*ctrf.Report, error) {
	return ParseTestResultsWithOptions(r, verbose, env, IdentityOptions{})
}

// ParseTestResultsWithOptions parses results with optional identity metadata.
//
// It runs a [Parser] and appends its output, on success, to the output returned by [GetBuildOutput].
// Use a [Parser] directly to convert several streams in one process.
func ParseTestResultsWithOptions(r io.Reader, verbose bool, env *ctrf.Environment, options IdentityOptions) (*ctrf.Report, error) {
	parser := Parser{Verbose: verbose, Env: env, Identity: options}
	report, err := parser.Parse(r)
	if err != nil {
		return nil, err
	}

	legacyBuildOutput.mu.Lock()
	legacyBuildOutput.lines = append(legacyBuildOutput.lines, parser.BuildOutput())
	legacyBuildOutput.mu.Unlock()

	return report, nil
}

// addResult adds a new test result to the report, filling out all the relevant details.
func addResult(report *ctrf.Report, result *ctrf.TestResult) {
	// Update the overall test count in the Summary
	report.Results.Summary.Tests++

	adjustStatusCount(report.Results.Summary, result.Status, 1)

	// Append the result to the report's results
	report.Results.Tests = append(report.Results.Tests, result)
}

func adjustStatusCount(summary *ctrf.Summary, status ctrf.TestStatus, delta int) {
	switch status {
	case ctrf.TestPassed:
		summary.Passed += delta
	case ctrf.TestFailed:
		summary.Failed += delta
	case ctrf.TestSkipped:
		summary.Skipped += delta
	case ctrf.TestPending:
		summary.Pending += delta
	default:
		summary.Other += delta
	}
}

func updateResult(report *ctrf.Report, oldResult, newResult *ctrf.TestResult) {
	// The previous final result becomes history only when another attempt finishes.
	history := oldResult.RetryAttempts
	history = append(history, ctrf.RetryAttempt{
		AttemptID: oldResult.AttemptID,
		Attempt:   len(oldResult.RetryAttempts) + 1,
		Status:    oldResult.Status,
		Message:   oldResult.Message,
		Duration:  oldResult.Duration,
		Start:     oldResult.Start,
		Stop:      oldResult.Stop,
	})
	newResult.RetryAttempts = history
	newResult.Retries = len(history)
	newResult.TestID = oldResult.TestID
	newResult.ExecutionID = oldResult.ExecutionID
	if newResult.Status == ctrf.TestPassed {
		for _, attempt := range newResult.RetryAttempts {
			if attempt.Status == ctrf.TestFailed {
				newResult.Flaky = true
				break
			}
		}
	}
	adjustStatusCount(report.Results.Summary, oldResult.Status, -1)
	adjustStatusCount(report.Results.Summary, newResult.Status, 1)
	if oldResult.Flaky {
		report.Results.Summary.Flaky--
	}
	if newResult.Flaky {
		report.Results.Summary.Flaky++
	}
	*oldResult = *newResult
}

// testKey identifies a test by its package and full name.
type testKey struct {
	pkg  string
	name string
}

func actionToTestResult(action string) ctrf.TestStatus {
	switch action {
	case ActionPass:
		return ctrf.TestPassed
	case ActionFail:
		return ctrf.TestFailed
	case ActionSkip:
		return ctrf.TestSkipped
	default:
		return ctrf.TestOther
	}
}

func generateTestMap() map[string][]string {
	tests := map[string][]string{}

	r := regexp.MustCompile(`Test.\w+`)
	if err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if !strings.HasSuffix(path, "_test.go") || err != nil {
			return nil
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}

		tests[path] = r.FindAllString(string(data), -1)

		return nil
	}); err != nil {
		return tests
	}

	return tests
}

func enrichReportWithFilenames(report *ctrf.Report) {
	tests := generateTestMap()

	for i, testResult := range report.Results.Tests {
		for file, names := range tests {
			for _, name := range names {
				if strings.Contains(testResult.Name, name) {
					report.Results.Tests[i].Filepath = file
				}
			}
		}
	}
}

// timedOutput is one line of a test's output, with its event time in milliseconds (0 if unparsable).
type timedOutput struct {
	at   int64
	text string
}

// attemptMessage joins the output of the attempt that started at startTime.
//
// Output older than startTime belongs to an earlier attempt and is left out.
// A startTime of 0 means the attempt has no known start: all output is kept.
func attemptMessage(output []timedOutput, startTime int64) string {
	var message strings.Builder
	for _, line := range output {
		if startTime != 0 && line.at < startTime {
			continue
		}
		message.WriteString(line.text)
	}

	return message.String()
}

func WriteReportToFile(filename string, report *ctrf.Report) error {
	err := report.WriteFile(filename)
	if err != nil {
		return err
	}
	fmt.Println("go-ctrf-json-reporter: successfully written ctrf json to", filename)
	return nil
}

// GetBuildOutput returns the output of every successful [ParseTestResults] call since the process started.
//
// Deprecated: use [Parser.BuildOutput], which holds the output of one stream only.
func GetBuildOutput() string {
	legacyBuildOutput.mu.Lock()
	defer legacyBuildOutput.mu.Unlock()

	return strings.Join(legacyBuildOutput.lines, "")
}

func secondsToMillis(seconds float64) int64 {
	return int64(seconds * 1000)
}

func parseTimeString(timeString string) (int64, error) {
	t, err := time.Parse(time.RFC3339Nano, timeString)
	if err != nil {
		return 0, err
	}
	return t.UnixNano() / int64(time.Millisecond), nil
}
