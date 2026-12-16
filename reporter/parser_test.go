package reporter_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/ctrf-io/go-ctrf-json-reporter/reporter"
	"github.com/stretchr/testify/require"
)

func outputStream(pkg string, lines int) string {
	var stream strings.Builder
	fmt.Fprintf(&stream, `{"Time":"2026-12-01T00:00:00Z","Action":"run","Package":%q,"Test":"TestOne"}`+"\n", pkg)
	for i := 0; i < lines; i++ {
		fmt.Fprintf(&stream, `{"Time":"2026-12-01T00:00:00Z","Action":"output","Package":%q,"Test":"TestOne","Output":"%s %d\n"}`+"\n", pkg, pkg, i)
	}
	fmt.Fprintf(&stream, `{"Time":"2026-12-01T00:00:01Z","Action":"pass","Package":%q,"Test":"TestOne","Elapsed":1}`+"\n", pkg)

	return stream.String()
}

func TestParserBuildOutputResetsOnParse(t *testing.T) {
	var parser reporter.Parser

	_, err := parser.Parse(strings.NewReader(outputStream("first", 2)))
	require.NoError(t, err)
	require.Equal(t, "first 0\nfirst 1\n", parser.BuildOutput())

	_, err = parser.Parse(strings.NewReader(outputStream("second", 1)))
	require.NoError(t, err)
	require.Equal(t, "second 0\n", parser.BuildOutput())
}

func TestParsersRunConcurrently(t *testing.T) {
	const streams = 8

	var wg sync.WaitGroup
	outputs := make([]string, streams)
	errs := make([]error, streams)
	for i := 0; i < streams; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()

			var parser reporter.Parser
			_, errs[i] = parser.Parse(strings.NewReader(outputStream(fmt.Sprintf("pkg%d", i), 100)))
			outputs[i] = parser.BuildOutput()
		}(i)
	}
	wg.Wait()

	for i := 0; i < streams; i++ {
		require.NoError(t, errs[i])
		require.Equal(t, 100, strings.Count(outputs[i], fmt.Sprintf("pkg%d ", i)))
		require.Equal(t, 100, strings.Count(outputs[i], "\n"))
	}
}

func TestParserSourceRoot(t *testing.T) {
	const pkg = "github.com/ctrf-io/go-ctrf-json-reporter/examples/flaky"
	stream := `{"Time":"2026-12-01T00:00:00Z","Action":"run","Package":"` + pkg + `","Test":"Test_Flaky_Pass"}
{"Time":"2026-12-01T00:00:01Z","Action":"pass","Package":"` + pkg + `","Test":"Test_Flaky_Pass","Elapsed":1}
`
	parser := reporter.Parser{SourceRoot: ".."}
	report, err := parser.Parse(strings.NewReader(stream))
	require.NoError(t, err)
	require.Len(t, report.Results.Tests, 1)
	require.Equal(t, "examples/flaky/flaky_test.go", report.Results.Tests[0].Filepath)
}

func TestParserWarnings(t *testing.T) {
	const stream = `{"Time":"not a time","Action":"run","Package":"p","Test":"TestOne"}
{"Time":"2026-12-01T00:00:01Z","Action":"pass","Package":"p","Test":"TestOne","Elapsed":1}
`
	var warnings strings.Builder
	parser := reporter.Parser{Warnings: &warnings}
	_, err := parser.Parse(strings.NewReader(stream))
	require.NoError(t, err)
	require.Contains(t, warnings.String(), "error parsing test event start time 'not a time'")

	var silent reporter.Parser
	_, err = silent.Parse(strings.NewReader(stream))
	require.NoError(t, err) // nil Warnings discards
}
