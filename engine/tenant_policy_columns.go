package engine

import (
	"database/sql"
)

// The policy's seven columns are read and written by three dialect stores. The
// conversions live here, once, rather than three times: a field added to
// TenantPolicy must be a compile error at every dialect, which is what stops a
// value being stored on one dialect and silently dropped on another.

// tenantPolicyFromColumns builds a TenantPolicy from the nullable columns.
// Non-positive days are dropped rather than carried: the table's CHECKs refuse
// them, so this is the second layer, and a row restored from a database whose
// CHECK was dropped cannot turn into a nonsensical window.
func tenantPolicyFromColumns(level sql.NullString, eventsDays sql.NullInt64, eventsForever bool,
	completedDays sql.NullInt64, completedForever bool,
	deadLetterDays sql.NullInt64, deadLetterForever bool) TenantPolicy {
	window := func(days sql.NullInt64, forever bool) RetentionWindow {
		if forever {
			return RetentionWindow{Forever: true}
		}
		if days.Valid && days.Int64 > 0 {
			return RetentionWindow{Days: int(days.Int64)}
		}
		return RetentionWindow{}
	}
	readLevel := ReadLoggingUnset
	if level.Valid {
		readLevel = ReadLoggingLevel(level.String)
	}
	return TenantPolicy{
		ReadLogging:         readLevel,
		RetentionEvents:     window(eventsDays, eventsForever),
		RetentionCompleted:  window(completedDays, completedForever),
		RetentionDeadLetter: window(deadLetterDays, deadLetterForever),
	}
}

// tenantPolicyToColumns is the inverse. A zero value is written as NULL (for a
// window, NULL days and false forever), never as 0: NULL is the column's
// documented "no value written", and writing 0 would fail the positive CHECK.
func tenantPolicyToColumns(p TenantPolicy) (
	level *string, eventsDays *int64, eventsForever bool,
	completedDays *int64, completedForever bool,
	deadLetterDays *int64, deadLetterForever bool) {
	levelCol := func(l ReadLoggingLevel) *string {
		if l == ReadLoggingUnset {
			return nil
		}
		s := string(l)
		return &s
	}
	windowCols := func(w RetentionWindow) (*int64, bool) {
		if w.Forever {
			return nil, true
		}
		if w.Days > 0 {
			d := int64(w.Days)
			return &d, false
		}
		return nil, false
	}
	level = levelCol(p.ReadLogging)
	eventsDays, eventsForever = windowCols(p.RetentionEvents)
	completedDays, completedForever = windowCols(p.RetentionCompleted)
	deadLetterDays, deadLetterForever = windowCols(p.RetentionDeadLetter)
	return level, eventsDays, eventsForever, completedDays, completedForever, deadLetterDays, deadLetterForever
}
