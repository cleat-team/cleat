package engine

import "database/sql"

// defaultTaskQueue is workflow_defs.task_queue's column default on all three
// dialects (migrations/{postgres,mysql,mssql}/001_schema.sql).
const defaultTaskQueue = "default"

// workflowDefTaskQueueParams turns WorkflowDef.TaskQueue into the two values the
// upserts bind: what an INSERT writes, and what the conflict arm writes. Empty
// is decided here rather than in SQL because SQL Server (and MySQL under a
// PAD SPACE collation) compares a whitespace-only string equal to ”.
func workflowDefTaskQueueParams(q string) (insert string, update sql.NullString) {
	if q == "" {
		return defaultTaskQueue, sql.NullString{}
	}
	return q, sql.NullString{String: q, Valid: true}
}
