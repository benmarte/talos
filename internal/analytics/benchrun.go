package analytics

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
)

// BenchPlan pins the prompt bytes before the first dispatch. In particular an
// earlier case cannot change the workload of a later configuration by editing
// the prompt file. The digest and the stage always see the very same bytes.
type BenchPlan struct {
	suite   *Suite
	prompts map[string][]byte
}

func (s *Suite) PlanBench(read func(string) ([]byte, error), export bool) (*BenchPlan, error) {
	if export && len(s.Configurations) != 1 {
		return nil, errors.New("--measurements requires exactly one configuration")
	}
	for _, c := range s.Configurations {
		if strings.ContainsFunc(c.Profile, unicode.IsControl) || c.Profile != strings.TrimSpace(c.Profile) {
			return nil, errors.New("invalid configuration profile")
		}
	}
	plan := &BenchPlan{suite: s, prompts: make(map[string][]byte)}
	for _, task := range s.Tasks {
		if strings.ContainsFunc(task.ID, unicode.IsControl) {
			return nil, errors.New("task id must fit one table field")
		}
		if export && task.Verify != nil && !benchCommand(*task.Verify) {
			return nil, errors.New("verify must contain a command")
		}
		if _, ok := plan.prompts[task.Prompt]; !ok {
			data, err := read(task.Prompt)
			if err != nil {
				return nil, errors.New("task " + showValue(task.ID) + ": cannot read prompt " + showValue(task.Prompt))
			}
			plan.prompts[task.Prompt] = data
		}
	}
	return plan, nil
}

func benchCommand(command string) bool {
	for line := range strings.SplitSeq(command, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			return true
		}
	}
	return false
}

// Run streams completed cases in suite order. A bad base or failed command is
// a result. A lost policy, interruption or I/O failure ends the entire run.
func (p *BenchPlan) Run(id BenchIdentity, table, measurements io.Writer, perform func(BenchConfiguration, BenchTask, []byte) (BenchRun, error)) error {
	if _, err := io.WriteString(table, BenchTable(nil)); err != nil {
		return err
	}
	var receipts *json.Encoder
	if measurements != nil {
		receipts = json.NewEncoder(measurements)
	}
	for _, configuration := range p.suite.Configurations {
		for _, task := range p.suite.Tasks {
			prompt := p.prompts[task.Prompt]
			run, err := perform(configuration, task, prompt)
			if err != nil {
				return err
			}
			if receipts != nil {
				err := receipts.Encode(BenchMeasurement(id, p.suite.Stage, task, prompt, run))
				if err != nil {
					return err
				}
			}
			row := BenchResult(configuration.Name, task, run)
			cost := "n/a"
			if row.Cost != nil {
				cost = row.Cost.String()
			}
			if _, err := fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%d\n", row.Configuration, row.Task, row.Outcome, cost, row.Seconds); err != nil {
				return err
			}
		}
	}
	return nil
}
