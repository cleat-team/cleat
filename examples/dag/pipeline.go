// Diamond DAG pipeline -- extract -> classify+translate -> summarize.
//
// Demonstrates:
//   - dagplugin.NewDAG / AddTask for building a diamond dependency graph
//   - dagplugin.(*DAG).Execute for level-by-level execution via ChildWorkflow/AwaitAllChildren
//   - Parent outputs flowing from upstream to downstream child workflows
//   - dagplugin.(*DAG).Output for retrieving individual task results after execution
//
// Build:
//
//	cleat build -o /tmp/out ./examples/dag/
package dagexample

import (
	"fmt"

	"github.com/cleat-team/cleat/cleat"
	dagplugin "github.com/cleat-team/cleat/cleat/dagrun"
)

// ---- Domain types ----

// DocumentInput is the input to the DAG pipeline.
type DocumentInput struct {
	Text string `json:"text"`
	Lang string `json:"lang,omitempty"`
}

// Pipeline is the durable workflow entry point. It builds a diamond DAG and
// executes it level by level:
//
//	extract -> classify + translate -> summarize
func Pipeline(h cleat.HostCalls, input DocumentInput) (string, error) {
	d := dagplugin.NewDAG()
	// Execute starts each child by task name and passes its parent outputs.
	d.AddTask("extract", nil, nil)
	d.AddTask("classify", []string{"extract"}, nil)
	d.AddTask("translate", []string{"extract"}, nil)
	d.AddTask("summarize", []string{"classify", "translate"}, nil)

	if err := d.Execute(h, input); err != nil {
		return "", err
	}

	result, ok := d.Output("summarize")
	if !ok {
		return "", fmt.Errorf("dag: no output for summarize task")
	}
	return result, nil
}
