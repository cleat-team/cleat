//go:build cgo

package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/cleat-team/cleat/engine"
)

// ComponentSources derives, for every component (WIT) identity, which trace flags have a source: engine.ClassifyHostCallTraceSourcesForTest
// reading the same three inputs engine's own real-tree agreement test feeds it (engine/hostcalltrace_test.go's realClassifierInputs): the
// engine's non-test Go sources, python-sdk/wit/cleat.wit, and the call table's returns_word rows keyed `wit:<identity>`.
//
// It exists because a component leg must pass these maps to the trace and to the d0 comparison (section 3.6). On a component, unlike a core
// module, a flag with no source is not a token the engine can produce, so `hasSource` has to be told which flags an identity can emit; a nil
// or empty map makes every flag sourceless and every d0 tuple UNMEASURED. An error here is the leg's UNMEASURED, never an empty map.
//
// Cached per process: the inputs are tracked files of one checkout and do not change under a run.
var (
	componentSourcesOnce sync.Once
	componentFlagSources map[string]engine.HostCallFlagSources
	componentReturnsWord map[string]bool
	componentSourcesErr  error
)

// ComponentSources returns the flag sources and the returns_word set for component identities.
func ComponentSources(root string) (map[string]engine.HostCallFlagSources, map[string]bool, error) {
	componentSourcesOnce.Do(func() {
		componentFlagSources, componentReturnsWord, componentSourcesErr = componentSources(root)
	})
	return componentFlagSources, componentReturnsWord, componentSourcesErr
}

func componentSources(root string) (map[string]engine.HostCallFlagSources, map[string]bool, error) {
	files, err := filepath.Glob(filepath.Join(root, "engine", "*.go"))
	if err != nil {
		return nil, nil, err
	}
	if len(files) == 0 {
		return nil, nil, fmt.Errorf("no engine sources under %s", filepath.Join(root, "engine"))
	}
	goSources := make(map[string][]byte, len(files))
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, err
		}
		goSources[filepath.Base(path)] = data
	}
	wit, err := os.ReadFile(filepath.Join(root, "python-sdk", "wit", "cleat.wit"))
	if err != nil {
		return nil, nil, err
	}
	rows, err := returnsWordRows(filepath.Join(root, "tests", "hostcalls", "calls.json"))
	if err != nil {
		return nil, nil, err
	}
	sources, returnsWord, err := engine.ClassifyHostCallTraceSourcesForTest(goSources, wit, rows)
	if err != nil {
		return nil, nil, fmt.Errorf("classifying the component trace sources: %w", err)
	}
	if len(sources) == 0 {
		return nil, nil, fmt.Errorf("the classifier derived no component flag sources from %s", root)
	}
	return sources, returnsWord, nil
}

// returnsWordRows reads the call table's returns_word rows keyed `wit:<identities.wit>`, skipping the rows that do not state one (a nil
// returns_word is not `false`: it is "this row does not use the word"). A row with no WIT identity is a core-only call and contributes nothing
// here, which is why the key is only taken when the identity is non-empty.
func returnsWordRows(path string) (map[string]bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var table struct {
		Calls []struct {
			Call       string `json:"call"`
			Identities struct {
				Wit string `json:"wit"`
			} `json:"identities"`
			ReturnsWord *bool `json:"returns_word"`
		} `json:"calls"`
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	rows := make(map[string]bool)
	for _, c := range table.Calls {
		if c.ReturnsWord == nil || c.Identities.Wit == "" {
			continue
		}
		rows["wit:"+c.Identities.Wit] = *c.ReturnsWord
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%s has no returns_word rows for component identities", path)
	}
	return rows, nil
}
