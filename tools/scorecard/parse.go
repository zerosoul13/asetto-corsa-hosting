package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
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
