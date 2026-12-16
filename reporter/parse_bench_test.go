package reporter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// streamSpec describes a synthetic "go test -json" stream.
type streamSpec struct {
	packages  int
	tests     int // per package
	lines     int // output lines per test
	failEvery int // one test in failEvery fails; 0 means none
}

// generateStream returns a deterministic "go test -json" stream for spec.
//
// Each package interleaves two tests at a time, as parallel tests do, so
// message capture cannot rely on events of one test being contiguous.
func generateStream(tb testing.TB, spec streamSpec) []byte {
	tb.Helper()

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	tick := 0
	emit := func(action, pkg, test, output string, elapsed float64) {
		tick++
		event := TestEvent{
			Time:    start.Add(time.Duration(tick) * time.Microsecond).Format(time.RFC3339Nano),
			Action:  action,
			Package: pkg,
			Test:    test,
			Output:  output,
			Elapsed: elapsed,
		}
		if err := enc.Encode(event); err != nil { //nolint:musttag // test2json emits untagged Go field names
			tb.Fatal(err)
		}
	}

	for p := 0; p < spec.packages; p++ {
		pkg := fmt.Sprintf("example.com/mod/pkg%03d", p)
		emit("start", pkg, "", "", 0)
		for t := 0; t < spec.tests; t += 2 {
			pair := []string{
				fmt.Sprintf("TestCase%05d/sub_%d", t, t%7),
				fmt.Sprintf("TestCase%05d/sub_%d", t+1, (t+1)%7),
			}
			for _, name := range pair {
				emit(ActionRun, pkg, name, "", 0)
			}
			for l := 0; l < spec.lines; l++ {
				for _, name := range pair {
					emit(ActionOutput, pkg, name, fmt.Sprintf("    %s: log line %d with some payload\n", name, l), 0)
				}
			}
			for i, name := range pair {
				action := ActionPass
				if spec.failEvery > 0 && (p*spec.tests+t+i)%spec.failEvery == 0 {
					action = ActionFail
				}
				emit(action, pkg, name, "", 0.01)
			}
		}
		emit(ActionPass, pkg, "", "", 1.5)
	}

	return buf.Bytes()
}

func BenchmarkParseTestResults(b *testing.B) {
	for _, bench := range []struct {
		name string
		spec streamSpec
	}{
		{"tests=1k/fail=1%", streamSpec{packages: 10, tests: 100, lines: 3, failEvery: 100}},
		{"tests=10k/fail=1%", streamSpec{packages: 50, tests: 200, lines: 3, failEvery: 100}},
		{"tests=10k/fail=50%", streamSpec{packages: 50, tests: 200, lines: 3, failEvery: 2}},
		{"tests=25k/fail=1%", streamSpec{packages: 100, tests: 250, lines: 3, failEvery: 100}},
		{"tests=100k/fail=1%", streamSpec{packages: 400, tests: 250, lines: 3, failEvery: 100}},
		{"tests=100k/fail=50%", streamSpec{packages: 400, tests: 250, lines: 3, failEvery: 2}},
	} {
		input := generateStream(b, bench.spec)

		b.Run(bench.name, func(b *testing.B) {
			b.SetBytes(int64(len(input)))
			b.ReportAllocs()
			b.ResetTimer()

			for i := 0; i < b.N; i++ {
				buildOutput = nil // package global, grows across calls

				if _, err := ParseTestResultsWithOptions(bytes.NewReader(input), false, nil, IdentityOptions{}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
