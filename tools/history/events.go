package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"path"
	"runtime/debug"
	"strings"

	"github.com/thtpark/fdn/internal/releasepolicy"
)

type testID struct{ pkg, name string }

// This adapter belongs to this repository's acceptance suite. Nothing in
// the assessment selects a command, package to run or test filter.
func requiredTests(read releasepolicy.Reader, a *releasepolicy.ReliabilityAssessment) (map[testID]string, error) {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Path == "" {
		return nil, fmt.Errorf("cannot identify the module under test")
	}
	required := map[testID]string{}
	for _, change := range a.Changes {
		for _, test := range change.FailureTests {
			if !strings.HasSuffix(test.Source, "_test.go") || !strings.HasPrefix(test.Case, "Test") {
				return nil, fmt.Errorf("cite a top-level unit test for %s", change.ID)
			}
			source, err := read(test.Source, 256<<10)
			if err != nil {
				return nil, err
			}
			f, err := parser.ParseFile(token.NewFileSet(), test.Source, source, parser.SkipObjectResolution)
			if err != nil {
				return nil, err
			}
			id := testID{path.Join(info.Main.Path, path.Dir(test.Source)), test.Case}
			found := false
			for _, decl := range f.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == test.Case && fn.Body != nil {
					found = true
					break
				}
			}
			if !found || required[id] != "" && required[id] != test.Source {
				return nil, fmt.Errorf("missing or ambiguous test declaration %s in %s", test.Case, test.Source)
			}
			required[id] = test.Source
		}
	}
	return required, nil
}

// Read fresh go test -json output through a pipe, with pipefail enforcing
// the exit status of the suite. Preserve package summaries and diagnostics
// for failed tests without logging successful tests' verbose output.
func checkTestEvents(r io.Reader, out io.Writer, required map[testID]string) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(nil, 1<<20)
	states := map[testID]string{}
	passed := map[string]bool{}
	output := map[testID]string{}
	failed := false
	for scanner.Scan() {
		var e struct{ Action, Package, Test, Output string }
		if err := json.Unmarshal(scanner.Bytes(), &e); err != nil {
			return fmt.Errorf("invalid test event: %w", err)
		}
		id := testID{e.Package, e.Test}
		switch e.Action {
		case "output", "build-output":
			if e.Test == "" {
				fmt.Fprint(out, e.Output)
			} else {
				log := output[id] + e.Output
				if len(log) > 64<<10 {
					log = log[len(log)-(64<<10):]
				}
				output[id] = log
			}
		case "fail", "build-fail":
			failed = true
			fmt.Fprint(out, output[id])
			delete(output, id)
		case "skip", "pass":
			if e.Test == "" && e.Action == "pass" {
				passed[e.Package] = true
			}
			delete(output, id)
		}
		top, _, subtest := strings.Cut(e.Test, "/")
		id.name = top
		if required[id] == "" {
			continue
		}
		if e.Action == "skip" {
			failed = true
			fmt.Fprintf(out, "Skipped required fault test %s in %s\n", e.Test, e.Package)
		}
		if !subtest && (e.Action == "run" || e.Action == "pass") {
			if e.Action == "run" && states[id] != "" || e.Action == "pass" && states[id] != "run" {
				failed = true
			}
			states[id] = e.Action
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	for id, source := range required {
		if states[id] != "pass" || !passed[id.pkg] {
			failed = true
			fmt.Fprintf(out, "Missing passing result for %s in %s\n", id.name, source)
		}
	}
	if failed {
		return fmt.Errorf("unit suite failed or reliability evidence is incomplete")
	}
	fmt.Fprintf(out, "Verified %d required reliability tests.\n", len(required))
	return nil
}
