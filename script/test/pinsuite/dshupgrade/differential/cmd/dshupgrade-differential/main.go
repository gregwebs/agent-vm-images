// Command dshupgrade-differential is the driver's one Go entry point: the census
// the Python recorder calls, and the freeze/verify/compare steps over the two
// sides' records. It holds no rules of its own -- every rule is in the package,
// where its controls are.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/gregwebs/agent-vm-images/script/test/pinsuite/dshupgrade/differential"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "dshupgrade-differential: %v\n", err)
		os.Exit(1)
	}
}

func run(arguments []string) error {
	if len(arguments) == 0 {
		return fmt.Errorf("usage: census ROOT | freeze --records FILE [--again FILE] --baseline PATH --manifest PATH | " +
			"verify --root DIR --baseline PATH --manifest PATH | " +
			"compare --root DIR --baseline PATH --manifest PATH --records FILE [--records FILE] [--partial]")
	}
	switch arguments[0] {
	case "census":
		return censusCommand(arguments[1:])
	case "freeze":
		return freezeCommand(arguments[1:])
	case "verify":
		return verifyCommand(arguments[1:])
	case "compare":
		return compareCommand(arguments[1:])
	default:
		return fmt.Errorf("unknown command %q", arguments[0])
	}
}

// censusCommand prints the census of one case root. The Python recorder calls it,
// so the Python side of the comparison uses this census and not a second one.
func censusCommand(arguments []string) error {
	if len(arguments) != 1 {
		return fmt.Errorf("usage: census ROOT")
	}
	entries, err := differential.Census(arguments[0])
	if err != nil {
		return err
	}
	body, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(os.Stdout, string(body))
	return err
}

func freezeCommand(arguments []string) error {
	set := flag.NewFlagSet("freeze", flag.ContinueOnError)
	records := set.String("records", "", "the Python recorder's first output")
	again := set.String("again", "", "the Python recorder's second output (the determinism check)")
	baselinePath := set.String("baseline", "", "where to write the baseline")
	manifestPath := set.String("manifest", "", "where to write the manifest")
	root := set.String("root", ".", "the repository root the manifest digests")
	if err := set.Parse(arguments); err != nil {
		return err
	}
	if *records == "" || *baselinePath == "" || *manifestPath == "" {
		return fmt.Errorf("freeze needs --records, --baseline and --manifest")
	}
	record, err := differential.LoadFile(*records)
	if err != nil {
		return fmt.Errorf("cannot read the Python record: %v", err)
	}
	var repeated *differential.File
	if *again != "" {
		repeated, err = differential.LoadFile(*again)
		if err != nil {
			return fmt.Errorf("cannot read the determinism record: %v", err)
		}
	}
	baseline, err := differential.Freeze(record, repeated)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*baselinePath), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*manifestPath), 0o755); err != nil {
		return err
	}
	file, err := os.Create(*baselinePath)
	if err != nil {
		return err
	}
	if err := differential.EncodeBaseline(file, baseline); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	manifest, err := differential.Compute(*root, *baselinePath)
	if err != nil {
		return err
	}
	if err := manifest.Write(*manifestPath); err != nil {
		return err
	}
	fmt.Printf("recorded %d cells in %d case directories (%d PASS lines)\n",
		len(baseline.Cells), baseline.Trailer.CaseDirs, baseline.Trailer.PassLines)
	return nil
}

func verifyCommand(arguments []string) error {
	set := flag.NewFlagSet("verify", flag.ContinueOnError)
	root := set.String("root", ".", "the repository root")
	baselinePath := set.String("baseline", "", "the recorded baseline")
	manifestPath := set.String("manifest", "", "the recorded manifest")
	if err := set.Parse(arguments); err != nil {
		return err
	}
	if *baselinePath == "" || *manifestPath == "" {
		return fmt.Errorf("verify needs --baseline and --manifest")
	}
	problems, err := differential.Verify(*root, *baselinePath, *manifestPath)
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return report(problems)
	}
	fmt.Printf("verified: the baseline and the manifest describe this tree and platform\n")
	return nil
}

func compareCommand(arguments []string) error {
	set := flag.NewFlagSet("compare", flag.ContinueOnError)
	root := set.String("root", ".", "the repository root")
	baselinePath := set.String("baseline", "", "the recorded baseline")
	manifestPath := set.String("manifest", "", "the recorded manifest")
	partial := set.Bool("partial", false, "compare only the cells this run made, and say it is not a gate")
	var recordPaths stringList
	set.Var(&recordPaths, "records", "one Go record file; pass it once per rotation")
	if err := set.Parse(arguments); err != nil {
		return err
	}
	if *baselinePath == "" || *manifestPath == "" || len(recordPaths) == 0 {
		return fmt.Errorf("compare needs --baseline, --manifest and at least one --records")
	}
	if *partial && os.Getenv("AGENT_VM_DSHUPGRADE_DIFFERENTIAL_PARTIAL") != "1" {
		return fmt.Errorf("a partial comparison is not a gate: set AGENT_VM_DSHUPGRADE_DIFFERENTIAL_PARTIAL=1 to run one")
	}
	problems, err := differential.Verify(*root, *baselinePath, *manifestPath)
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return report(problems)
	}
	baseline, err := differential.LoadBaselineFile(*baselinePath)
	if err != nil {
		return fmt.Errorf("cannot read the baseline: %v", err)
	}
	rotations := make([]differential.Rotation, 0, len(recordPaths))
	for index, path := range recordPaths {
		file, err := differential.LoadFile(path)
		if err != nil {
			return fmt.Errorf("cannot read %s: %v", path, err)
		}
		cells, err := differential.Prepare(file)
		if err != nil {
			return fmt.Errorf("%s: %v", path, err)
		}
		rotations = append(rotations, differential.Rotation{Number: index + 1, File: file, Cells: cells})
	}
	if *partial {
		return comparePartial(baseline, rotations[0])
	}
	results, problems := differential.Compare(baseline, rotations)
	if len(problems) > 0 {
		return report(problems)
	}
	failed := false
	for _, result := range results {
		fmt.Println(result.Line())
		for _, problem := range result.Problems {
			fmt.Fprintf(os.Stderr, "dshupgrade differential: %s\n", problem)
		}
		if !result.OK() {
			failed = true
		}
	}
	if failed {
		return fmt.Errorf("the Go records do not reproduce the baseline")
	}
	return nil
}

// comparePartial compares the cells one family's run made, and says in its own
// line that it is not a gate: a partial run cannot report the floor, and a line
// that looked like the full one would be a floor claimed over fewer cells.
func comparePartial(baseline *differential.Baseline, rotation differential.Rotation) error {
	result, problems := differential.ComparePartial(baseline, rotation)
	if len(problems) > 0 {
		return report(problems)
	}
	fmt.Printf("dshupgrade differential: PARTIAL — %d of %d cells compared; not a gate\n",
		result.Matched, len(baseline.Cells))
	for _, problem := range result.Problems {
		fmt.Fprintf(os.Stderr, "dshupgrade differential: %s\n", problem)
	}
	if len(result.Problems) > 0 || result.Matched == 0 {
		return fmt.Errorf("the partial run does not match the baseline")
	}
	return nil
}

// report prints every problem and returns one error, so the process fails once
// with all of what is wrong.
func report(problems []string) error {
	for _, problem := range problems {
		fmt.Fprintf(os.Stderr, "dshupgrade differential: %s\n", problem)
	}
	return fmt.Errorf("%d problem(s)", len(problems))
}

// stringList collects a flag given more than once, in the order it was given.
type stringList []string

func (l *stringList) String() string { return fmt.Sprint([]string(*l)) }

func (l *stringList) Set(value string) error {
	*l = append(*l, value)
	return nil
}
