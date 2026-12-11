package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Direction says which way a metric improves.
type Direction int

const (
	HigherBetter Direction = iota
	LowerBetter
)

// Metric is one scorecard number. Key is "<family>/<package>" or
// "<family>/total", with the package as a module-relative directory.
type Metric struct {
	Key    string
	Value  float64
	Better Direction
}

// statements counts the statements of one package, and how many of them ran.
type statements struct{ covered, total int }

// parseCoverage reads a Go coverprofile and returns statement coverage per
// package and in total, in percent. A block the profile lists more than once
// (one entry per test binary) counts once, covered if any entry covered it.
func parseCoverage(r io.Reader, module string) ([]Metric, error) {
	scanner := bufio.NewScanner(r)
	if !scanner.Scan() || !strings.HasPrefix(scanner.Text(), "mode: ") {
		return nil, errors.Join(errors.New("coverprofile: missing mode line"), scanner.Err())
	}
	type block struct {
		stmts   int
		covered bool
	}
	blocks := map[string]block{}
	for line := 2; scanner.Scan(); line++ {
		text := strings.TrimSpace(scanner.Text())
		if text == "" {
			continue
		}
		id, stmts, count, err := parseBlock(text, module)
		if err != nil {
			return nil, fmt.Errorf("coverprofile line %d: %w", line, err)
		}
		previous := blocks[id]
		blocks[id] = block{stmts: stmts, covered: previous.covered || count > 0}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read coverprofile: %w", err)
	}
	if len(blocks) == 0 {
		return nil, errors.New("coverprofile: no blocks")
	}

	packages := map[string]statements{}
	var total statements
	for id, b := range blocks {
		file, _, _ := strings.Cut(id, ":")
		pkg := packageOf(file, module)
		s := packages[pkg]
		s.total += b.stmts
		total.total += b.stmts
		if b.covered {
			s.covered += b.stmts
			total.covered += b.stmts
		}
		packages[pkg] = s
	}

	var metrics []Metric
	for pkg, s := range packages {
		if s.total > 0 {
			metrics = append(metrics, Metric{Key: "coverage/" + pkg, Value: percent(s.covered, s.total), Better: HigherBetter})
		}
	}
	sortMetrics(metrics)
	if total.total > 0 {
		metrics = append(metrics, Metric{Key: "coverage/total", Value: percent(total.covered, total.total), Better: HigherBetter})
	}
	return metrics, nil
}

// parseBlock parses one coverprofile block line,
// "<import path>/file.go:<range> <statements> <count>", into the block's
// file:range id, its statement count and its hit count.
func parseBlock(text, module string) (id string, stmts, count int, err error) {
	fields := strings.Fields(text)
	if len(fields) != 3 {
		return "", 0, 0, fmt.Errorf("want 3 fields, got %q", text)
	}
	file, _, ok := strings.Cut(fields[0], ":")
	if !ok {
		return "", 0, 0, fmt.Errorf("no block range in %q", fields[0])
	}
	if !strings.HasPrefix(file, module+"/") {
		return "", 0, 0, fmt.Errorf("%q is outside module %s", file, module)
	}
	if stmts, err = strconv.Atoi(fields[1]); err != nil {
		return "", 0, 0, fmt.Errorf("statement count: %w", err)
	}
	if count, err = strconv.Atoi(fields[2]); err != nil {
		return "", 0, 0, fmt.Errorf("hit count: %w", err)
	}
	return fields[0], stmts, count, nil
}

// packageOf maps a file's import path to its module-relative package
// directory, "." for the module root.
func packageOf(file, module string) string {
	dir := path.Dir(file)
	if dir == module {
		return "."
	}
	return strings.TrimPrefix(dir, module+"/")
}

// percent is part/whole in percent, rounded to two decimals so that float
// noise never reads as a change.
func percent(part, whole int) float64 {
	return math.Round(float64(part)*10000/float64(whole)) / 100
}

func sortMetrics(metrics []Metric) {
	sort.Slice(metrics, func(i, j int) bool { return metrics[i].Key < metrics[j].Key })
}

// Function is one line of gocyclo output: a function's cyclomatic
// complexity, and where it lives. Package is the module-relative directory,
// not gocyclo's short package name.
type Function struct {
	Complexity int
	Name       string
	Package    string
	Pos        string // file:line:column
}

// cycloThreshold is the complexity a function must exceed to count in the
// cyclo-over15 family.
const cycloThreshold = 15

// parseCyclo reads gocyclo output, one function per line:
// "<complexity> <package> <function> <file:line:column>", run from the module
// root so that paths are module-relative. The function name may hold spaces
// (a generic receiver), so it is everything between the package and the
// position.
func parseCyclo(r io.Reader) ([]Function, error) {
	var functions []Function
	scanner := bufio.NewScanner(r)
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimSpace(scanner.Text())
		if text == "" {
			continue
		}
		fields := strings.Fields(text)
		if len(fields) < 4 {
			return nil, fmt.Errorf("gocyclo line %d: want 4 fields, got %q", line, text)
		}
		complexity, err := strconv.Atoi(fields[0])
		if err != nil {
			return nil, fmt.Errorf("gocyclo line %d: complexity: %w", line, err)
		}
		pos := fields[len(fields)-1]
		file, _, ok := strings.Cut(pos, ":")
		if !ok || !strings.HasSuffix(file, ".go") || !filepath.IsLocal(file) {
			return nil, fmt.Errorf("gocyclo line %d: %q is not a module-relative file position", line, pos)
		}
		functions = append(functions, Function{
			Complexity: complexity,
			Name:       strings.Join(fields[2:len(fields)-1], " "),
			Package:    path.Dir(file),
			Pos:        pos,
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read gocyclo output: %w", err)
	}
	if len(functions) == 0 {
		return nil, errors.New("gocyclo output: no functions")
	}
	return functions, nil
}

// cycloMetrics summarizes function complexity per package and in total: the
// maximum, the mean (two decimals), and how many functions exceed
// cycloThreshold. Lower is better for all three.
func cycloMetrics(functions []Function) []Metric {
	type summary struct{ count, sum, max, over int }
	add := func(s summary, complexity int) summary {
		s.count++
		s.sum += complexity
		s.max = max(s.max, complexity)
		if complexity > cycloThreshold {
			s.over++
		}
		return s
	}
	packages := map[string]summary{}
	var total summary
	for _, function := range functions {
		packages[function.Package] = add(packages[function.Package], function.Complexity)
		total = add(total, function.Complexity)
	}
	packages["total"] = total
	metrics := make([]Metric, 0, 3*len(packages))
	for pkg, s := range packages {
		metrics = append(metrics,
			Metric{Key: "cyclo-avg/" + pkg, Value: math.Round(float64(s.sum)*100/float64(s.count)) / 100, Better: LowerBetter},
			Metric{Key: "cyclo-max/" + pkg, Value: float64(s.max), Better: LowerBetter},
			Metric{Key: "cyclo-over15/" + pkg, Value: float64(s.over), Better: LowerBetter},
		)
	}
	sortMetrics(metrics)
	return metrics
}

// parseMutation reads a gremlins --output JSON report and returns test
// efficacy per package: killed / (killed + lived), in percent, as gremlins
// computes it. A package with no killed or lived mutant has no efficacy.
func parseMutation(r io.Reader) ([]Metric, error) {
	var report struct {
		Files *[]struct {
			Mutations []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"mutations"`
		} `json:"files"`
	}
	if err := json.NewDecoder(r).Decode(&report); err != nil {
		return nil, fmt.Errorf("gremlins JSON: %w", err)
	}
	if report.Files == nil {
		return nil, errors.New("gremlins JSON: no files field")
	}
	type tally struct{ killed, lived int }
	tallies := map[string]tally{}
	for _, file := range *report.Files {
		for _, mutation := range file.Mutations {
			// The ID starts with the module-relative file path:
			// internal/lifecycle/state.go:Func:MUTATOR#1.
			name, _, _ := strings.Cut(mutation.ID, ":")
			if !strings.HasSuffix(name, ".go") {
				return nil, fmt.Errorf("gremlins JSON: mutation id %q does not start with a file path", mutation.ID)
			}
			pkg := path.Dir(name)
			t := tallies[pkg]
			switch mutation.Status {
			case "KILLED":
				t.killed++
			case "LIVED":
				t.lived++
			}
			tallies[pkg] = t
		}
	}
	var metrics []Metric
	for pkg, t := range tallies {
		if t.killed+t.lived > 0 {
			metrics = append(metrics, Metric{Key: "mutation/" + pkg, Value: percent(t.killed, t.killed+t.lived), Better: HigherBetter})
		}
	}
	sortMetrics(metrics)
	return metrics, nil
}
