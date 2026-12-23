package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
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

// conversion is one input file and the outcome of its conversion.
//
// It holds the summary instead of the report, so that a report can be freed as soon as it is written.
type conversion struct {
	input  string
	output string
	values map[string]string
	info   fs.FileInfo // nil when the input could not be found

	summary ctrf.Summary
	failed  bool  // the report has a failed test or a failed build
	err     error // the input could not be found, or could not be converted
}

// planConversions expands args into conversions, and reports the files skipped because -match rejected them.
//
// A directory is walked in lexical order, for .json files only. A path that cannot be read becomes a conversion
// with err set, so that the other inputs are still converted.
//
// Every output path is resolved here, before any input is read: two inputs with the same output file, or an output that
// is also an input, are errors.
func planConversions(args []string, matcher *fileMatcher, output *outputTemplate) ([]*conversion, []string, error) {
	var conversions []*conversion
	var skipped []string
	seen := make(map[string]bool)

	// first returns true the first time it is called with a path, relative or absolute.
	first := func(path string) bool {
		key := path
		if abs, err := filepath.Abs(path); err == nil {
			key = abs
		}
		if seen[key] {
			return false
		}
		seen[key] = true

		return true
	}
	fail := func(path string, err error) {
		if first(path) {
			conversions = append(conversions, &conversion{input: path, err: err})
		}
	}
	add := func(path string, info fs.FileInfo, explicit bool) {
		if !first(path) {
			return
		}
		values, ok := matcher.match(path)
		if !ok {
			if explicit {
				skipped = append(skipped, path)
			}

			return
		}
		conversions = append(conversions, &conversion{input: path, info: info, values: values})
	}

	for _, arg := range args {
		arg = filepath.Clean(arg)
		info, err := os.Stat(arg)
		if err != nil {
			fail(arg, err)

			continue
		}
		if !info.IsDir() {
			add(arg, info, true)

			continue
		}
		walkJSON(arg, func(path string, info fs.FileInfo) { add(path, info, false) }, fail)
	}

	if len(conversions) == 0 {
		return nil, skipped, errors.New("no input file matches")
	}
	if err := planOutputs(conversions, output); err != nil {
		return nil, nil, err
	}

	return conversions, skipped, nil
}

// walkJSON calls add for each .json file under dir, in lexical order, and fail for each path it cannot read.
//
// It follows dir when it is a symbolic link, and skips the links found below.
func walkJSON(dir string, add func(string, fs.FileInfo), fail func(string, error)) {
	root, err := filepath.EvalSymlinks(dir) // WalkDir does not follow its root
	if err != nil {
		fail(dir, err)

		return
	}

	// The callback records errors and returns nil, to walk the rest of the tree.
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			fail(path, err)

			return nil
		}
		if !entry.Type().IsRegular() || filepath.Ext(path) != ".json" {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			fail(path, err)

			return nil
		}
		add(path, info)

		return nil
	})
}

// planOutputs sets the output path of every conversion whose input was found.
func planOutputs(conversions []*conversion, output *outputTemplate) error {
	type planned struct {
		*conversion

		target outputTarget
	}

	outputs := make([]planned, 0, len(conversions))
	for _, c := range conversions {
		if c.err != nil {
			continue
		}
		c.output = filepath.Clean(output.render(c.input, c.values))
		target := newOutputTarget(c.output)
		if input, ok := inputAt(target.file, conversions); ok {
			return fmt.Errorf("output %s is also an input: it would overwrite %s", c.output, input)
		}
		for _, other := range outputs {
			if other.output == c.output {
				return fmt.Errorf(
					"inputs %s and %s both write %s: merging reports is not supported, add a placeholder to -output",
					other.input, c.input, c.output,
				)
			}
			if other.target.same(target) {
				return fmt.Errorf(
					"inputs %s and %s both write the same file, as %s and %s: merging reports is not supported",
					other.input, c.input, other.output, c.output,
				)
			}
		}
		outputs = append(outputs, planned{conversion: c, target: target})
	}

	return nil
}

// inputAt returns the input stored in file, if any. A nil file does not exist yet.
//
// It compares files instead of paths, to see through links and case-insensitive file systems.
func inputAt(file fs.FileInfo, conversions []*conversion) (string, bool) {
	if file == nil {
		return "", false
	}
	for _, c := range conversions {
		if c.info != nil && os.SameFile(file, c.info) {
			return c.input, true
		}
	}

	return "", false
}

// maxLinks caps the symbolic links followed from an output path, to stop on a cycle.
const maxLinks = 40

// outputTarget identifies the file that [os.Create] opens for an output path, whether or not it exists.
type outputTarget struct {
	file fs.FileInfo // nil when the file does not exist

	// dir and base locate a file to create. dir is nil when the directory does not exist.
	dir  fs.FileInfo
	base string
}

// newOutputTarget follows links in path, including a link to a file that does not exist: [os.Create] creates its target.
func newOutputTarget(path string) outputTarget {
	if file, err := os.Stat(path); err == nil {
		return outputTarget{file: file}
	}

	for i := 0; i < maxLinks; i++ {
		link, err := os.Readlink(path)
		if err != nil {
			break // not a link
		}
		if !filepath.IsAbs(link) {
			// filepath.Join would drop "x/..", which is wrong when x is a link
			dir, _ := filepath.Split(path)
			link = dir + link
		}
		path = link
	}

	dir, base := filepath.Split(path)
	target := outputTarget{base: base}
	if info, err := os.Stat(dir + "."); err == nil {
		target.dir = info
	}

	return target
}

// same returns true when t and other are the same file, or would create the same file.
func (t outputTarget) same(other outputTarget) bool {
	if t.file != nil && other.file != nil {
		return os.SameFile(t.file, other.file)
	}
	if t.file != nil || other.file != nil || t.dir == nil || other.dir == nil {
		return false
	}

	return t.base == other.base && os.SameFile(t.dir, other.dir)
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
		if c.failed {
			failedReports++
		}
		if !cmd.quiet {
			fmt.Fprintf(cmd.writer, "go-ctrf-json-reporter: %s -> %s: %d tests, %d passed, %d failed, %d skipped\n",
				c.input, c.output, c.summary.Tests, c.summary.Passed, c.summary.Failed, c.summary.Skipped)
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

// convertAll runs the conversions on at most workers goroutines, except those whose input was not found.
func convertAll(cmd *commandContext, conversions []*conversion, workers int, matcher *fileMatcher) {
	jobs := make(chan *conversion)
	var wg sync.WaitGroup
	for i := 0; i < workers && i < len(conversions); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range jobs {
				c.err = convert(cmd, c, matcher)
			}
		}()
	}
	for _, c := range conversions {
		if c.err == nil {
			jobs <- c
		}
	}
	close(jobs)
	wg.Wait()
}

// convert writes the report of c.input to c.output, and stores its summary in c.
func convert(cmd *commandContext, c *conversion, matcher *fileMatcher) error {
	file, err := os.Open(c.input)
	if err != nil {
		return err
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
		return fmt.Errorf("error parsing test results: %w", err)
	}
	if err := report.WriteFile(c.output); err != nil {
		return fmt.Errorf("error writing the report to file: %w", err)
	}

	c.summary = *report.Results.Summary
	c.failed, err = reportFailed(report)

	return err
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
