// Command scorecard reports code quality numbers (coverage, cyclomatic
// complexity, mutation efficacy) against the committed quality/baseline.json, and ratchets
// that baseline. Run it from the module root.
//
//	scorecard report -baseline B -cover C -cyclo G [-mutation M ...] [-summary S] [-json J]
//	scorecard update -baseline B -cover C -cyclo G [-mutation M ...]
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
)

// errRegressed is returned when an enforcing baseline sees a regression.
var errRegressed = errors.New("quality regressed against the baseline")

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type options struct {
	baseline, cover, cyclo, summary, json string
	mutation                              []string
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("expected subcommand: report or update")
	}
	command := args[0]
	if command != "report" && command != "update" {
		return fmt.Errorf("unknown subcommand %q: expected report or update", command)
	}

	var opts options
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&opts.baseline, "baseline", "", "baseline JSON path")
	flags.StringVar(&opts.cover, "cover", "", "go test coverprofile path")
	flags.StringVar(&opts.cyclo, "cyclo", "", "gocyclo output path")
	flags.Func("mutation", "gremlins JSON report path (repeatable)", func(path string) error {
		opts.mutation = append(opts.mutation, path)
		return nil
	})
	if command == "report" {
		flags.StringVar(&opts.summary, "summary", "", "append the markdown table here, e.g. $GITHUB_STEP_SUMMARY")
		flags.StringVar(&opts.json, "json", "", "write the machine-readable report here")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if opts.baseline == "" || opts.cover == "" || opts.cyclo == "" {
		return fmt.Errorf("%s requires -baseline, -cover and -cyclo", command)
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("%s takes no arguments, got %q", command, flags.Args())
	}

	var base Baseline
	if err := readJSON(opts.baseline, &base); err != nil {
		return err
	}
	current, functions, err := measure(opts)
	if err != nil {
		return err
	}
	if command == "update" {
		return writeBaseline(opts.baseline, raise(base, current))
	}
	return report(base, compare(base, current), functions, opts, stdout)
}

// measure parses every tool output into metrics, and returns the functions
// gocyclo measured for the report's top list.
func measure(opts options) ([]Metric, []Function, error) {
	module, err := readModulePath("go.mod")
	if err != nil {
		return nil, nil, err
	}
	var metrics []Metric
	var functions []Function
	err = parseFile(opts.cover, func(r io.Reader) error {
		coverage, parseErr := parseCoverage(r, module)
		metrics = append(metrics, coverage...)
		return parseErr
	})
	if err != nil {
		return nil, nil, err
	}
	err = parseFile(opts.cyclo, func(r io.Reader) (err error) {
		functions, err = parseCyclo(r)
		metrics = append(metrics, cycloMetrics(functions)...)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	for _, path := range opts.mutation {
		err = parseFile(path, func(r io.Reader) error {
			mutation, parseErr := parseMutation(r)
			metrics = append(metrics, mutation...)
			return parseErr
		})
		if err != nil {
			return nil, nil, err
		}
	}
	return metrics, functions, nil
}

func report(base Baseline, results []Result, functions []Function, opts options, stdout io.Writer) error {
	counts := map[Status]int{}
	for _, result := range results {
		counts[result.Status]++
	}
	table := markdown(base.Enforce, results, counts) + topFunctions(functions, 5)
	if _, err := io.WriteString(stdout, table); err != nil {
		return err
	}
	if opts.summary != "" {
		if err := appendFile(opts.summary, table); err != nil {
			return err
		}
	}
	if opts.json != "" {
		data, err := json.MarshalIndent(struct {
			Enforce   bool     `json:"enforce"`
			Regressed int      `json:"regressed"`
			Results   []Result `json:"results"`
		}{base.Enforce, counts[Regressed], results}, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(opts.json, append(data, '\n'), 0o600); err != nil {
			return fmt.Errorf("write %s: %w", opts.json, err)
		}
	}
	// A metric that stops being measured fails too: measuring less must not
	// pass the gate. Deleting a package means deleting its baseline keys.
	if base.Enforce && counts[Regressed]+counts[Missing] > 0 {
		return fmt.Errorf("%w: %d metric(s) regressed, %d missing", errRegressed, counts[Regressed], counts[Missing])
	}
	return nil
}

func markdown(enforce bool, results []Result, counts map[Status]int) string {
	var b strings.Builder
	if enforce {
		b.WriteString("## Quality scorecard (enforcing)\n\nA regression beyond tolerance, or a missing metric, fails this job.\n\n")
	} else {
		b.WriteString("## Quality scorecard (report only)\n\nRegressions are reported, never fail the build.\n\n")
	}
	fmt.Fprintf(&b, "%d regressed, %d improved, %d same, %d new, %d missing.\n\n",
		counts[Regressed], counts[Improved], counts[Same], counts[New], counts[Missing])
	b.WriteString("| Metric | Baseline | Current | Δ | Status |\n| --- | ---: | ---: | ---: | --- |\n")
	for _, result := range results {
		delta := "n/a"
		if result.Baseline != nil && result.Current != nil {
			// Round so float noise never prints as -0.000000001.
			d := math.Round((*result.Current-*result.Baseline)*100) / 100
			delta = formatNumber(d)
			if d > 0 {
				delta = "+" + delta
			}
		}
		status := string(result.Status)
		if result.Status == Regressed {
			status = "**" + status + "**"
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", result.Key, formatValue(result.Baseline), formatValue(result.Current), delta, status)
	}
	return b.String()
}

// topFunctions renders the n most complex functions, so the reader sees
// where to act.
func topFunctions(functions []Function, n int) string {
	sorted := slices.Clone(functions)
	slices.SortStableFunc(sorted, func(a, b Function) int { return b.Complexity - a.Complexity })
	var b strings.Builder
	b.WriteString("\n### Most complex functions\n\n| Complexity | Function | Position |\n| ---: | --- | --- |\n")
	for _, function := range sorted[:min(n, len(sorted))] {
		position := function.Pos
		if i := strings.LastIndex(position, ":"); i > 0 {
			position = position[:i] // file:line; the column adds nothing
		}
		fmt.Fprintf(&b, "| %d | %s | %s |\n", function.Complexity, function.Name, position)
	}
	return b.String()
}

func formatValue(v *float64) string {
	if v == nil {
		return "n/a"
	}
	return formatNumber(*v)
}

func formatNumber(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func readModulePath(gomod string) (string, error) {
	var module string
	err := parseFile(gomod, func(r io.Reader) error {
		scanner := bufio.NewScanner(r)
		for scanner.Scan() {
			if rest, ok := strings.CutPrefix(strings.TrimSpace(scanner.Text()), "module "); ok {
				module = strings.Trim(strings.TrimSpace(rest), `"`)
				return nil
			}
		}
		return errors.Join(errors.New("no module line"), scanner.Err())
	})
	return module, err
}

// parseFile opens path and hands it to parse, naming the file in any error.
func parseFile(path string, parse func(io.Reader) error) error {
	//nolint:gosec // Input paths are explicit CLI arguments.
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	parseErr := parse(file)
	closeErr := file.Close()
	if err := errors.Join(parseErr, closeErr); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func readJSON(path string, v any) error {
	return parseFile(path, func(r io.Reader) error { return json.NewDecoder(r).Decode(v) })
}

func writeBaseline(path string, base Baseline) error {
	data, err := json.MarshalIndent(base, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func appendFile(path, text string) error {
	//nolint:gosec // The summary path is an explicit CLI argument ($GITHUB_STEP_SUMMARY in CI).
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := io.WriteString(file, text)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return fmt.Errorf("append %s: %w", path, err)
	}
	return nil
}
