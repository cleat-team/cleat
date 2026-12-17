-- cleat#4202: zero selects the operator default, including for existing definitions.
ALTER TABLE workflow_defs
    ADD COLUMN IF NOT EXISTS max_memory_mb INT NOT NULL DEFAULT 0
        CONSTRAINT workflow_defs_max_memory_mb_nonnegative CHECK (max_memory_mb >= 0);
