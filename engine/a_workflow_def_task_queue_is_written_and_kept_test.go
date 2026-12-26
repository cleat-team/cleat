package engine

import (
	"context"
	"testing"
)

// cleat#4878 S1: WorkflowDef.TaskQueue is written on insert (empty means the
// schema default) and, on a redeploy, an empty value keeps the stored queue
// while a non-empty one replaces it. Every read path is compared, because the
// three handles have separate column lists and Scans that drift independently.
// Steps C and D also change MinVersion so a pass cannot mean "the conflict arm
// did not run". Step G pins that a whitespace-only queue is a value on every
// dialect: SQL Server and MySQL PAD SPACE collations compare it equal to ”.
func TestWorkflowDefTaskQueueIsWrittenAndKept(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()

			deploy := func(name, queue string, minVersion int) {
				t.Helper()
				if err := store.DeployWorkflowDef(ctx, &WorkflowDef{
					Name: name, Version: 1,
					WASMBytes:  []byte{0x00, 0x61, 0x73, 0x6d},
					ABIVersion: 1, MinVersion: minVersion,
					TaskQueue: queue,
				}); err != nil {
					t.Fatalf("deploy %s queue=%q: %v", name, queue, err)
				}
			}
			read := func(name string) (get, byName, all string, minVersion int) {
				t.Helper()
				d, err := store.GetWorkflowDef(ctx, name, 1)
				if err != nil || d == nil {
					t.Fatalf("GetWorkflowDef %s: %v (def=%v)", name, err, d)
				}
				get, minVersion = d.TaskQueue, d.MinVersion
				for label, n := range map[string]string{"byName": name, "all": ""} {
					defs, err := store.ListWorkflowDefs(ctx, n)
					if err != nil {
						t.Fatalf("ListWorkflowDefs(%q): %v", n, err)
					}
					found := false
					for _, x := range defs {
						if x.Name == name && x.Version == 1 {
							found = true
							if label == "byName" {
								byName = x.TaskQueue
							} else {
								all = x.TaskQueue
							}
						}
					}
					if !found {
						t.Fatalf("ListWorkflowDefs(%q) (%s) lacks %s v1", n, label, name)
					}
				}
				return
			}
			step := func(letter, meaning, name, want string, wantMin int) {
				t.Helper()
				get, byName, all, min := read(name)
				if get != want || byName != want || all != want || min != wantMin {
					t.Fatalf("step %s (%s): get=%q byName=%q all=%q minVersion=%d, want %q from all three and minVersion %d",
						letter, meaning, get, byName, all, min, want, wantMin)
				}
			}

			deploy("tq-custom", "gpu", 1)
			step("A", "a custom queue is written on insert", "tq-custom", "gpu", 1)

			deploy("tq-empty", "", 1)
			step("B", "an empty queue on insert writes the schema default", "tq-empty", "default", 1)

			deploy("tq-empty", "", 2)
			step("C", "an empty redeploy over the default stays default", "tq-empty", "default", 2)

			deploy("tq-custom", "", 2)
			step("D", "an older caller's empty redeploy keeps the stored queue", "tq-custom", "gpu", 2)

			deploy("tq-custom", "high-memory", 2)
			step("E", "a non-empty redeploy updates", "tq-custom", "high-memory", 2)

			deploy("tq-custom", "default", 2)
			step("F", "an explicit default is a value and updates", "tq-custom", "default", 2)

			deploy("tq-custom", " ", 2)
			step("G", "a whitespace-only queue is stored verbatim", "tq-custom", " ", 2)
		})
	}
}
