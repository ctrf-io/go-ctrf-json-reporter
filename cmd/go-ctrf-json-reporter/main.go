package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"

	"github.com/ctrf-io/go-ctrf-json-reporter/ctrf"
	"github.com/ctrf-io/go-ctrf-json-reporter/reporter"
)

// commandContext holds the global context of the command: flags, arguments and standard streams.
type commandContext struct {
	commandFlags

	args      []string // input files or directories; none means stdin
	reader    io.Reader
	writer    io.Writer // makes it easier to test execute() independently
	errWriter io.Writer
}

// commandFlags stores parsed command line flags.
type commandFlags struct {
	runID       string
	shardID     string
	outputFile  string
	verbose     bool
	quiet       bool
	appName     string
	appVersion  string
	oSPlatform  string
	oSRelease   string
	oSVersion   string
	buildName   string
	buildNumber string
	sourceRoot  string

	match               string
	rejectUnknownGroups bool
}

// NOTE(fredbi)
// Suggestions (future enhancements):
//
//   - outputFile could be provided as an io.Writer: this makes the package easier to test
//   - outputFile is currently required but could default to stdout
//   - outputFile set to "-" would also mean stdout (common with unix-like tools)

func main() {
	var ctx commandContext
	ctx.reader = os.Stdin
	ctx.writer = os.Stdout
	ctx.errWriter = os.Stderr

	registerFlags(&ctx.commandFlags)
	ctx.args = flag.Args()

	run := execute
	if len(ctx.args) > 0 {
		run = executeInputs
	}
	if err := run(&ctx); err != nil {
		if ctx.quiet {
			os.Exit(1) // exit silently
		}

		log.Fatalf("%v", err)
	}
}

func execute(cmd *commandContext) error {
	env := ctrfEnvFromFlags(cmd)
	effectiveVerbose := cmd.verbose && !cmd.quiet

	parser := reporter.Parser{
		Verbose:    effectiveVerbose,
		Env:        env,
		Identity:   reporter.IdentityOptions{RunID: cmd.runID, ShardID: cmd.shardID},
		SourceRoot: cmd.sourceRoot,
	}
	if !cmd.quiet {
		parser.Warnings = os.Stderr
	}
	report, err := parser.Parse(cmd.reader)
	if err != nil {
		return fmt.Errorf("error parsing test results: %w", err)
	}

	err = report.WriteFile(cmd.outputFile)
	if err != nil {
		return fmt.Errorf("error writing the report to file: %w", err)
	}
	if !cmd.quiet {
		fmt.Fprintln(cmd.writer, "go-ctrf-json-reporter: successfully written ctrf json to", cmd.outputFile)
	}

	if !cmd.verbose && !cmd.quiet { // when verbose is enabled, output is already written during parsing
		fmt.Fprint(cmd.writer, parser.BuildOutput())
	}

	buildFailed, err := reportFailed(report)
	if err != nil {
		return err
	}
	if buildFailed {
		return errors.New("build failed")
	}

	return nil
}

// reportFailed reports whether report records a build failure or a failed test.
func reportFailed(report *ctrf.Report) (bool, error) {
	if report.Results.Summary.Failed > 0 {
		return true, nil
	}
	if report.Results.Extra == nil {
		return false, nil
	}

	extraMap, isMap := report.Results.Extra.(map[string]any)
	if !isMap {
		err := fmt.Errorf("expected a map, but got %T instead", report.Results.Extra)
		return false, fmt.Errorf("error extracting report results: %w", err)
	}
	_, buildFail := extraMap["buildFail"]
	_, failedBuild := extraMap["FailedBuild"]

	return buildFail || failedBuild, nil
}

func registerFlags(flags *commandFlags) {
	flag.StringVar(&flags.runID, "runId", "", "Logical run ID shared by coordinated reports")
	flag.StringVar(&flags.shardID, "shardId", "", "Partition producing this document")
	flag.BoolVar(&flags.verbose, "verbose", false, "Enable verbose output")
	flag.BoolVar(&flags.verbose, "v", false, "Enable verbose output (shorthand)")
	flag.BoolVar(&flags.quiet, "quiet", false, "Disable all log output")
	flag.BoolVar(&flags.quiet, "q", false, "Disable all log output (shorthand)")

	flag.StringVar(&flags.outputFile, "output", "ctrf-report.json",
		"The output file for the test results. With input files, {group} and {input} placeholders name one file per input.")
	flag.StringVar(&flags.outputFile, "o", "ctrf-report.json", "The output file for the test results (shorthand)")
	flag.StringVar(&flags.match, "match", "",
		"Regular expression matched against input file names. Named groups set report fields, e.g. (?P<osPlatform>[^.]+).")
	flag.BoolVar(&flags.rejectUnknownGroups, "reject-unknown-groups", false,
		"Fail when -match has a group that is not a report field, instead of adding it to environment.extra.")

	flag.StringVar(&flags.appName, "appName", "", "The name of the application being tested.")
	flag.StringVar(&flags.appVersion, "appVersion", "", "The version of the application being tested.")
	flag.StringVar(&flags.oSPlatform, "osPlatform", "", "The operating system platform (e.g., Windows, Linux).")
	flag.StringVar(&flags.oSRelease, "osRelease", "", "The release version of the operating system.")
	flag.StringVar(&flags.oSVersion, "osVersion", "", "The version number of the operating system.")
	flag.StringVar(&flags.buildName, "buildName", "", "The name of the build (e.g., feature branch name).")
	flag.StringVar(&flags.buildNumber, "buildNumber", "", "The build number or identifier.")
	flag.StringVar(&flags.sourceRoot, "sourceRoot", ".", "The directory searched for go.mod and _test.go files to set each test's filePath.")

	// parsing errors result in os.Exit(1). Perhaps we should call the flagset version and capture the error instead.
	flag.Parse()
}

func ctrfEnvFromFlags(cmd *commandContext) *ctrf.Environment {
	if cmd.appName == "" && cmd.appVersion == "" && cmd.oSPlatform == "" &&
		cmd.oSRelease == "" && cmd.oSVersion == "" && cmd.buildName == "" &&
		cmd.buildNumber == "" {
		return nil
	}
	return &ctrf.Environment{
		AppName:     cmd.appName,
		AppVersion:  cmd.appVersion,
		OSPlatform:  cmd.oSPlatform,
		OSRelease:   cmd.oSRelease,
		OSVersion:   cmd.oSVersion,
		BuildName:   cmd.buildName,
		BuildNumber: cmd.buildNumber,
	}
}
