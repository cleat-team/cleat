-- READ: MySQL is single-tenant (docs/explanation/security-model.md); drop removes the database.
CREATE TABLE IF NOT EXISTS workflow_retention_sweeps (
 tenant_id char(36) NOT NULL,
 arm varchar(32) NOT NULL,
 cutoff timestamp(6) NOT NULL,
 swept_at timestamp(6) NOT NULL,
 rows_deleted bigint NULL,
 rows_cleared bigint NULL,
 PRIMARY KEY (tenant_id, arm),
 CONSTRAINT ck_workflow_retention_sweeps_arm CHECK (arm IN ('events', 'completed', 'dead_lettered'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
