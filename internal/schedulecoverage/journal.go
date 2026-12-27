package schedulecoverage

import (
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
)

// Generation states as the journal records them.
const (
	GenIssued   = "issued"
	GenActive   = "active"
	GenRevoking = "revoking"
	GenRevoked  = "revoked"
)

// Recovery kinds. KindController is the controller's own recovery: nothing precedes it,
// so it is never prepared.
const (
	RecoveryRollback   = "rollback"
	RecoveryRestore    = "restore"
	RecoveryFailover   = "failover"
	RecoveryInPlace    = "in_place"
	RecoveryController = "controller"
)

// FenceRevoke is the fence kind of a plain revocation.
const FenceRevoke = "revoke"

// GenerationRecord is one generation as the journal knows it.
type GenerationRecord struct {
	Deployment, Incarnation, Generation uuid.UUID
	State                               string
}

// LineageHistory is what the journal knows about one lineage. Marks is every enrolled
// event naming it plus every mark_committed for it (event id to the evidence recorded).
// Pending is the kind of an unfinished recovery, or empty.
type LineageHistory struct {
	Marks       map[uuid.UUID]Evidence
	Generations []GenerationRecord
	Pending     string
}

// Latest is the lineage's newest generation.
func (h LineageHistory) Latest() (GenerationRecord, bool) {
	if len(h.Generations) == 0 {
		return GenerationRecord{}, false
	}
	return h.Generations[len(h.Generations)-1], true
}

// Open reports a generation that is issued, active or revoking.
func (h LineageHistory) Open() (GenerationRecord, bool) {
	g, ok := h.Latest()
	if !ok || g.State == GenRevoked {
		return GenerationRecord{}, false
	}
	return g, true
}

// Explains reports whether the journal issued exactly these ids to this lineage.
func (h LineageHistory) Explains(deployment, incarnation, generation uuid.UUID) bool {
	for _, g := range h.Generations {
		if g.Deployment == deployment && g.Incarnation == incarnation && g.Generation == generation {
			return true
		}
	}
	return false
}

// Journal is the Ledger plus the lifecycle view the generation lifecycle needs. FileLedger
// implements it; a Ledger that does not cannot back a lifecycle.
type Journal interface {
	Ledger
	History(lineage uuid.UUID) LineageHistory
	Issued(id uuid.UUID) bool
}

func isLifecycleType(t string) bool {
	switch t {
	case EventGenerationIssued, EventGenerationActivated, EventGenerationRevoking, EventGenerationRevoked,
		EventRecoveryPrepared, EventFenceEstablished, EventLineageReconciled:
		return true
	}
	return false
}

func isPreparedKind(k string) bool {
	switch k {
	case RecoveryRollback, RecoveryRestore, RecoveryFailover, RecoveryInPlace:
		return true
	}
	return false
}

type lineageIdx struct {
	marks   map[uuid.UUID]Evidence
	gens    []GenerationRecord
	pending string
}

// lifecycleIndex is the journal's lifecycle state, rebuilt by replay and kept in step by
// Append. check is pure; apply mutates and assumes check passed.
type lifecycleIndex struct {
	lineages map[uuid.UUID]*lineageIdx
	issued   map[uuid.UUID]bool
}

func newLifecycleIndex() lifecycleIndex {
	return lifecycleIndex{lineages: map[uuid.UUID]*lineageIdx{}, issued: map[uuid.UUID]bool{}}
}

func (x *lifecycleIndex) of(l uuid.UUID) *lineageIdx {
	li := x.lineages[l]
	if li == nil {
		li = &lineageIdx{marks: map[uuid.UUID]Evidence{}}
		x.lineages[l] = li
	}
	return li
}

func (x *lifecycleIndex) addMark(l, event uuid.UUID, ev Evidence) { x.of(l).marks[event] = ev }

func (x *lifecycleIndex) history(l uuid.UUID) LineageHistory {
	h := LineageHistory{Marks: map[uuid.UUID]Evidence{}}
	li := x.lineages[l]
	if li == nil {
		return h
	}
	for k, v := range li.marks {
		h.Marks[k] = v
	}
	h.Generations = append([]GenerationRecord(nil), li.gens...)
	h.Pending = li.pending
	return h
}

func parseIDs(e Event, fields ...string) ([]uuid.UUID, error) {
	vals := map[string]string{"lineage": e.Lineage, "deployment": e.Deployment, "incarnation": e.Incarnation, "generation": e.Generation}
	out := make([]uuid.UUID, 0, len(fields))
	for _, f := range fields {
		id, err := uuid.Parse(vals[f])
		if err != nil {
			return nil, fmt.Errorf("%s event: %s is not a UUID", e.Type, f)
		}
		out = append(out, id)
	}
	return out, nil
}

// latestIs returns the lineage's newest generation when it has the given id.
func (li *lineageIdx) latestIs(t string, gen uuid.UUID) (*GenerationRecord, error) {
	if li == nil || len(li.gens) == 0 {
		return nil, fmt.Errorf("%s event for a lineage that has no generation", t)
	}
	g := &li.gens[len(li.gens)-1]
	if g.Generation != gen {
		return nil, fmt.Errorf("%s event names a generation that is not the lineage's latest", t)
	}
	return g, nil
}

func (x *lifecycleIndex) check(e Event) error {
	switch e.Type {
	case EventGenerationIssued:
		ids, err := parseIDs(e, "lineage", "deployment", "incarnation", "generation")
		if err != nil {
			return err
		}
		lineage, inc, gen := ids[0], ids[2], ids[3]
		if inc == gen {
			return fmt.Errorf("generation_issued event uses one id as both incarnation and generation")
		}
		if x.issued[inc] || x.issued[gen] {
			return fmt.Errorf("generation_issued event reuses an incarnation or generation id that was issued before")
		}
		li := x.lineages[lineage]
		if li != nil {
			if len(li.gens) > 0 && li.gens[len(li.gens)-1].State != GenRevoked {
				return fmt.Errorf("generation_issued event while the lineage already has an open generation")
			}
			if li.pending != "" {
				return fmt.Errorf("generation_issued event while a %s recovery is pending", li.pending)
			}
		}
	case EventGenerationActivated, EventGenerationRevoking, EventGenerationRevoked:
		ids, err := parseIDs(e, "lineage", "generation")
		if err != nil {
			return err
		}
		g, err := x.lineages[ids[0]].latestIs(e.Type, ids[1])
		if err != nil {
			return err
		}
		ok := false
		switch e.Type {
		case EventGenerationActivated:
			ok = g.State == GenIssued
		case EventGenerationRevoking:
			ok = g.State == GenIssued || g.State == GenActive
		case EventGenerationRevoked:
			ok = g.State != GenRevoked
		}
		if !ok {
			return fmt.Errorf("%s event for a generation that is %s", e.Type, g.State)
		}
	case EventRecoveryPrepared:
		ids, err := parseIDs(e, "lineage")
		if err != nil {
			return err
		}
		if !isPreparedKind(e.Kind) {
			return fmt.Errorf("recovery_prepared event has kind %q; only rollback, restore, failover and in_place are prepared", truncate(e.Kind))
		}
		if li := x.lineages[ids[0]]; li != nil {
			if len(li.gens) > 0 && li.gens[len(li.gens)-1].State != GenRevoked {
				return fmt.Errorf("recovery_prepared event while the lineage has an open generation")
			}
			if li.pending != "" && li.pending != e.Kind {
				return fmt.Errorf("recovery_prepared event for %s while a %s recovery is pending", e.Kind, li.pending)
			}
		}
	case EventFenceEstablished:
		if _, err := parseIDs(e, "lineage", "incarnation"); err != nil {
			return err
		}
		if e.Kind == "" {
			return fmt.Errorf("fence_established event has no kind")
		}
	case EventLineageReconciled:
		ids, err := parseIDs(e, "lineage")
		if err != nil {
			return err
		}
		pending := ""
		if li := x.lineages[ids[0]]; li != nil {
			pending = li.pending
		}
		switch {
		case e.Kind == RecoveryController && pending == "":
		case e.Kind != RecoveryController && isPreparedKind(e.Kind) && pending == e.Kind:
		default:
			return fmt.Errorf("lineage_reconciled event for %q with %s", truncate(e.Kind), pendingText(pending))
		}
	default:
		return fmt.Errorf("unknown event type")
	}
	return nil
}

func pendingText(p string) string {
	if p == "" {
		return "no recovery pending"
	}
	return "a " + p + " recovery pending"
}

func (x *lifecycleIndex) apply(e Event) {
	lineage, _ := uuid.Parse(e.Lineage)
	switch e.Type {
	case EventGenerationIssued:
		dep, _ := uuid.Parse(e.Deployment)
		inc, _ := uuid.Parse(e.Incarnation)
		gen, _ := uuid.Parse(e.Generation)
		x.issued[inc], x.issued[gen] = true, true
		li := x.of(lineage)
		li.gens = append(li.gens, GenerationRecord{Deployment: dep, Incarnation: inc, Generation: gen, State: GenIssued})
	case EventGenerationActivated:
		x.lineages[lineage].gens[len(x.lineages[lineage].gens)-1].State = GenActive
	case EventGenerationRevoking:
		x.lineages[lineage].gens[len(x.lineages[lineage].gens)-1].State = GenRevoking
	case EventGenerationRevoked:
		x.lineages[lineage].gens[len(x.lineages[lineage].gens)-1].State = GenRevoked
	case EventRecoveryPrepared:
		x.of(lineage).pending = e.Kind
	case EventLineageReconciled:
		x.of(lineage).pending = ""
	}
}

// jsonLine renders an event as one journal line.
func jsonLine(e Event) ([]byte, error) {
	b, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}
