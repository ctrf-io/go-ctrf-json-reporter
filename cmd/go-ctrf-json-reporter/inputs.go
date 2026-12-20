package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/ctrf-io/go-ctrf-json-reporter/ctrf"
	"github.com/ctrf-io/go-ctrf-json-reporter/reporter"
)

// Group names that set a field of the report instead of going to environment.extra.
const (
	groupRunID       = "runId"
	groupShardID     = "shardId"
	placeholderInput = "input"
)

// environmentGroups maps a group name to the environment field it sets.
var environmentGroups = map[string]func(*ctrf.Environment, string){ //nolint:gochecknoglobals // fixed lookup table
	"appName":     func(env *ctrf.Environment, v string) { env.AppName = v },
	"appVersion":  func(env *ctrf.Environment, v string) { env.AppVersion = v },
	"osPlatform":  func(env *ctrf.Environment, v string) { env.OSPlatform = v },
	"osRelease":   func(env *ctrf.Environment, v string) { env.OSRelease = v },
	"osVersion":   func(env *ctrf.Environment, v string) { env.OSVersion = v },
	"buildName":   func(env *ctrf.Environment, v string) { env.BuildName = v },
	"buildNumber": func(env *ctrf.Environment, v string) { env.BuildNumber = v },
}

func knownGroup(name string) bool {
	_, ok := environmentGroups[name]

	return ok || name == groupRunID || name == groupShardID
}

// fileMatcher selects input files by base name and extracts the values of the named groups of -match.
type fileMatcher struct {
	re     *regexp.Regexp // nil selects every *.json file
	groups []string       // named groups, in the order they appear in the expression
}

func newFileMatcher(expr string, rejectUnknown bool) (*fileMatcher, error) {
	if expr == "" {
		return &fileMatcher{}, nil
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, fmt.Errorf("invalid -match: %w", err)
	}

	matcher := &fileMatcher{re: re}
	var unknown []string
	for _, name := range re.SubexpNames() {
		if name == "" {
			continue
		}
		matcher.groups = append(matcher.groups, name)
		if !knownGroup(name) {
			unknown = append(unknown, name)
		}
	}
	if rejectUnknown && len(unknown) > 0 {
		return nil, fmt.Errorf("-match has unknown groups %s (-reject-unknown-groups is set)", strings.Join(unknown, ", "))
	}

	return matcher, nil
}

// match returns the non-empty values of the named groups for the base name of path, and whether the name matched.
func (m *fileMatcher) match(path string) (map[string]string, bool) {
	base := filepath.Base(path)
	if m.re == nil {
		return map[string]string{}, strings.HasSuffix(base, ".json")
	}

	submatches := m.re.FindStringSubmatch(base)
	if submatches == nil {
		return nil, false
	}
	values := make(map[string]string)
	for i, name := range m.re.SubexpNames() {
		if name != "" && submatches[i] != "" {
			values[name] = submatches[i]
		}
	}

	return values, true
}

// outputTemplate renders -output for one input, replacing {group} and {input} placeholders.
type outputTemplate struct {
	text string
}

var placeholder = regexp.MustCompile(`\{(\w+)\}`)

// newOutputTemplate rejects placeholders that name neither a group of matcher nor {input}.
func newOutputTemplate(text string, matcher *fileMatcher) (*outputTemplate, error) {
	allowed := map[string]bool{placeholderInput: true}
	for _, name := range matcher.groups {
		allowed[name] = true
	}
	for _, found := range placeholder.FindAllStringSubmatch(text, -1) {
		if !allowed[found[1]] {
			return nil, fmt.Errorf("-output uses {%s}, which is neither a group of -match nor {input}", found[1])
		}
	}

	return &outputTemplate{text: text}, nil
}

func (t *outputTemplate) render(input string, values map[string]string) string {
	return placeholder.ReplaceAllStringFunc(t.text, func(found string) string {
		name := found[1 : len(found)-1]
		if name == placeholderInput {
			return strings.TrimSuffix(filepath.Base(input), ".json")
		}

		return values[name]
	})
}

// conversion is one input file and the report it produces.
type conversion struct {
	input  string
	output string
	values map[string]string

	report *ctrf.Report
	err    error
}

// planConversions expands args into conversions, and reports the files skipped because -match rejected them.
//
// A directory is walked in lexical order. Every output path is resolved here, before any input is read:
// two inputs with the same output, or an output that is also an input, are errors.
func planConversions(args []string, matcher *fileMatcher, output *outputTemplate) ([]*conversion, []string, error) {
	var conversions []*conversion
	var skipped []string
	seen := make(map[string]bool)

	add := func(path string, explicit bool) {
		clean := filepath.Clean(path)
		if seen[clean] {
			return
		}
		values, ok := matcher.match(clean)
		if !ok {
			if explicit {
				skipped = append(skipped, clean)
			}

			return
		}
		seen[clean] = true
		conversions = append(conversions, &conversion{input: clean, values: values})
	}

	for _, arg := range args {
		info, err := os.Stat(arg)
		if err != nil {
			return nil, nil, err
		}
		if !info.IsDir() {
			add(arg, true)

			continue
		}
		var files []string
		err = filepath.WalkDir(arg, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.Type().IsRegular() {
				files = append(files, path)
			}

			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		sort.Strings(files)
		for _, file := range files {
			add(file, false)
		}
	}

	if len(conversions) == 0 {
		return nil, skipped, errors.New("no input file matches")
	}

	outputs := make(map[string]string)
	for _, c := range conversions {
		c.output = filepath.Clean(output.render(c.input, c.values))
		if seen[c.output] {
			return nil, nil, fmt.Errorf("output %s is also an input", c.output)
		}
		if other, dup := outputs[c.output]; dup {
			return nil, nil, fmt.Errorf(
				"inputs %s and %s both write %s: merging reports is not supported, add a placeholder to -output",
				other, c.input, c.output,
			)
		}
		outputs[c.output] = c.input
	}

	return conversions, skipped, nil
}

// executeInputs converts the input files named by the command arguments, each to its own report.
//
// It prints one line per input, unless -quiet is set, and converts the other inputs when one fails.
func executeInputs(cmd *commandContext) error {
	matcher, err := newFileMatcher(cmd.match, cmd.rejectUnknownGroups)
	if err != nil {
		return err
	}
	output, err := newOutputTemplate(cmd.outputFile, matcher)
	if err != nil {
		return err
	}
	conversions, skipped, err := planConversions(cmd.args, matcher, output)
	if !cmd.quiet {
		for _, path := range skipped {
			fmt.Fprintf(cmd.errWriter, "go-ctrf-json-reporter: skipping %s: name does not match -match\n", path)
		}
	}
	if err != nil {
		return err
	}

	// Streamed output from several files at once would interleave: -verbose converts one file at a time.
	workers := runtime.GOMAXPROCS(0)
	if cmd.verbose && !cmd.quiet {
		workers = 1
	}
	convertAll(cmd, conversions, workers, matcher)

	var failedInputs, failedReports int
	for _, c := range conversions {
		if c.err != nil {
			failedInputs++
			if !cmd.quiet {
				fmt.Fprintf(cmd.errWriter, "go-ctrf-json-reporter: %s: %v\n", c.input, c.err)
			}

			continue
		}
		failed, err := reportFailed(c.report)
		if err != nil {
			return err
		}
		if failed {
			failedReports++
		}
		if !cmd.quiet {
			summary := c.report.Results.Summary
			fmt.Fprintf(cmd.writer, "go-ctrf-json-reporter: %s -> %s: %d tests, %d passed, %d failed, %d skipped\n",
				c.input, c.output, summary.Tests, summary.Passed, summary.Failed, summary.Skipped)
		}
	}

	switch {
	case failedInputs > 0:
		return fmt.Errorf("%d of %d inputs could not be converted", failedInputs, len(conversions))
	case failedReports > 0:
		return errors.New("build failed")
	default:
		return nil
	}
}

// convertAll runs the conversions on at most workers goroutines, and stores each result in its conversion.
func convertAll(cmd *commandContext, conversions []*conversion, workers int, matcher *fileMatcher) {
	jobs := make(chan *conversion)
	var wg sync.WaitGroup
	for i := 0; i < workers && i < len(conversions); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range jobs {
				c.report, c.err = convert(cmd, c, matcher)
			}
		}()
	}
	for _, c := range conversions {
		jobs <- c
	}
	close(jobs)
	wg.Wait()
}

func convert(cmd *commandContext, c *conversion, matcher *fileMatcher) (*ctrf.Report, error) {
	file, err := os.Open(c.input)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	parser := reporter.Parser{
		Verbose:    cmd.verbose && !cmd.quiet,
		Env:        environmentFor(cmd, c.values),
		Identity:   identityFor(cmd, c.values, matcher),
		SourceRoot: cmd.sourceRoot,
	}
	if !cmd.quiet {
		parser.Warnings = cmd.errWriter
	}
	report, err := parser.Parse(file)
	if err != nil {
		return nil, fmt.Errorf("error parsing test results: %w", err)
	}
	if err := report.WriteFile(c.output); err != nil {
		return nil, fmt.Errorf("error writing the report to file: %w", err)
	}

	return report, nil
}

// environmentFor applies the group values over the environment set by flags.
//
// Unknown groups go to environment.extra. It returns nil when nothing is set, as [ctrfEnvFromFlags] does.
func environmentFor(cmd *commandContext, values map[string]string) *ctrf.Environment {
	var env ctrf.Environment
	if fromFlags := ctrfEnvFromFlags(cmd); fromFlags != nil {
		env = *fromFlags
	}

	extra := make(map[string]any)
	set := false
	for name, value := range values {
		if setter, ok := environmentGroups[name]; ok {
			setter(&env, value)
			set = true

			continue
		}
		if !knownGroup(name) {
			extra[name] = value
		}
	}
	if len(extra) > 0 {
		env.Extra = extra
		set = true
	}
	if !set && ctrfEnvFromFlags(cmd) == nil {
		return nil
	}

	return &env
}

// identityFor sets the run and shard identifiers from groups or flags.
//
// With -match and no explicit shard, the shard is the group values joined by "-", in the order of the expression.
func identityFor(cmd *commandContext, values map[string]string, matcher *fileMatcher) reporter.IdentityOptions {
	identity := reporter.IdentityOptions{RunID: cmd.runID, ShardID: cmd.shardID}
	if v, ok := values[groupRunID]; ok {
		identity.RunID = v
	}
	if v, ok := values[groupShardID]; ok {
		identity.ShardID = v
	}
	if identity.ShardID != "" || matcher.re == nil {
		return identity
	}

	var parts []string
	for _, name := range matcher.groups {
		if name == groupRunID {
			continue
		}
		if v, ok := values[name]; ok {
			parts = append(parts, v)
		}
	}
	identity.ShardID = strings.Join(parts, "-")

	return identity
}
