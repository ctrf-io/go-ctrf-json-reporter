package reporter

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ctrf-io/go-ctrf-json-reporter/ctrf"
)

// Parser converts a "go test -json" stream into a CTRF report.
//
// The zero value parses with no environment and default identity.
// A Parser must not be used by several goroutines at once.
// Use one Parser per goroutine to convert streams concurrently: separate parsers share no state.
type Parser struct {
	// Verbose prints each output line to stdout as it is decoded.
	Verbose bool

	// Env is copied into the report's environment. It may be nil.
	Env *ctrf.Environment

	// Identity sets the run, shard and test identifiers of the report.
	Identity IdentityOptions

	// SourceRoot is the directory searched for go.mod and _test.go files to set each test's filePath.
	// Empty means the current directory. Paths in the report are relative to it, with forward slashes.
	SourceRoot string

	// Warnings receives one line per event whose time cannot be parsed. Nil discards them.
	Warnings io.Writer

	buildOutput []string
}

// Parse reads events from r until EOF and returns the report they describe.
//
// Parse returns an error if r holds invalid JSON or if [IdentityOptions] are invalid.
// Each call resets the output returned by [Parser.BuildOutput].
func (p *Parser) Parse(r io.Reader) (*ctrf.Report, error) {
	p.buildOutput = nil
	if err := validateIdentityOptions(p.Identity); err != nil {
		return nil, err
	}

	state := newParseState(p.Env, p.Identity, &p.buildOutput)
	if p.Warnings != nil {
		state.warnings = p.Warnings
	}
	decoder := json.NewDecoder(r)
	for {
		var event TestEvent
		if err := decoder.Decode(&event); err == io.EOF { //nolint:musttag // test2json emits untagged Go field names
			break
		} else if err != nil {
			return nil, err
		}

		if p.Verbose && (event.Action == ActionBuildOutput || event.Action == ActionOutput) {
			fmt.Print(event.Output) //nolint:forbidigo // Verbose prints to stdout by contract
		}

		if err := state.handle(event); err != nil {
			return nil, err
		}
	}

	report := state.finish()
	root := p.SourceRoot
	if root == "" {
		root = "."
	}
	newSourceIndex(root).enrich(report)

	return report, nil
}

// BuildOutput returns the build and test output of the last call to [Parser.Parse], in stream order.
func (p *Parser) BuildOutput() string {
	return strings.Join(p.buildOutput, "")
}

// parseState holds what one call to [Parser.Parse] accumulates.
type parseState struct {
	report   *ctrf.Report
	identity IdentityOptions

	startTimes    map[testKey]int64
	results       map[testKey]*ctrf.TestResult
	pendingOutput map[testKey][]timedOutput

	extra             map[string]any
	buildOutputEvents []TestEvent
	buildFailEvents   []TestEvent
	buildFailed       bool
	buildOutput       *[]string
	warnings          io.Writer
}

func newParseState(env *ctrf.Environment, identity IdentityOptions, buildOutput *[]string) *parseState {
	report := ctrf.NewReport("gotest", env)
	applyReportIdentity(report, identity)
	report.Results.Summary.Start = time.Now().UnixNano() / int64(time.Millisecond)

	state := &parseState{
		report:            report,
		identity:          identity,
		startTimes:        make(map[testKey]int64),
		results:           make(map[testKey]*ctrf.TestResult),
		pendingOutput:     make(map[testKey][]timedOutput),
		extra:             make(map[string]any),
		buildOutputEvents: make([]TestEvent, 0),
		buildFailEvents:   make([]TestEvent, 0),
		buildOutput:       buildOutput,
		warnings:          io.Discard,
	}
	report.Results.Extra = state.extra

	return state
}

// handle records one event.
//
// After a "build-fail" event, handle records nothing more.
// Parse still decodes the rest of the stream, for verbose output and decoding errors.
func (s *parseState) handle(event TestEvent) error {
	if s.buildFailed {
		return nil
	}

	if event.Action == ActionFail {
		s.extra["FailedBuild"] = true
	}

	switch event.Action {
	case ActionBuildOutput:
		s.buildOutputEvents = append(s.buildOutputEvents, event)
		s.extra["buildOutput"] = s.buildOutputEvents
		*s.buildOutput = append(*s.buildOutput, event.Output)

		return nil
	case ActionBuildFail:
		s.buildFailEvents = append(s.buildFailEvents, event)
		s.extra["buildFail"] = s.buildFailEvents
		s.buildFailed = true

		return nil
	case ActionOutput:
		*s.buildOutput = append(*s.buildOutput, event.Output)
	}

	if event.Test == "" {
		return nil
	}

	return s.handleTestEvent(event)
}

// handleTestEvent records an event that carries a test name.
func (s *parseState) handleTestEvent(event TestEvent) error {
	key := testKey{event.Package, event.Test}
	eventTime, err := parseTimeString(event.Time)
	if err != nil {
		fmt.Fprintf(s.warnings, "error parsing test event start time '%s' : %v\n", event.Time, err)
	} else {
		summary := s.report.Results.Summary
		if eventTime < summary.Start {
			summary.Start = eventTime
		}
		if eventTime > summary.Stop {
			summary.Stop = eventTime
		}
		if event.Action == ActionRun {
			s.startTimes[key] = eventTime
		}
	}

	switch event.Action {
	case ActionOutput:
		// Keep the output until the test completes: a failure uses it as its message.
		s.pendingOutput[key] = append(s.pendingOutput[key], timedOutput{at: eventTime, text: event.Output})

		return nil
	case ActionPass, ActionFail, ActionSkip:
		return s.complete(key, event, eventTime)
	default:
		return nil
	}
}

// complete records a finished test attempt, as a new result or as a retry of an earlier one.
//
// The duration comes from the event's Elapsed field, which accounts for parallel tests and setup.
// Only failures carry a message.
func (s *parseState) complete(key testKey, event TestEvent, stopTime int64) error {
	startTime, ok := s.startTimes[key]
	if ok {
		delete(s.startTimes, key)
	}

	message := ""
	if event.Action == ActionFail {
		message = attemptMessage(s.pendingOutput[key], startTime)
	}
	delete(s.pendingOutput, key)

	result := &ctrf.TestResult{
		Suite:    []string{event.Package},
		Name:     event.Test,
		Status:   actionToTestResult(event.Action),
		Duration: secondsToMillis(event.Elapsed),
		Message:  message,
		Start:    startTime,
		Stop:     stopTime,
	}
	if err := applyTestIdentity(result, event.Package, s.identity); err != nil {
		return err
	}

	if existing := s.results[key]; existing != nil {
		updateResult(s.report, existing, result)

		return nil
	}
	addResult(s.report, result)
	s.results[key] = result

	return nil
}

// finish returns the report once the stream is exhausted.
func (s *parseState) finish() *ctrf.Report {
	// Keep empty reports writable without changing event timing for test results.
	if len(s.report.Results.Tests) == 0 {
		s.report.Results.Summary.Stop = s.report.Results.Summary.Start
	}

	return s.report
}
