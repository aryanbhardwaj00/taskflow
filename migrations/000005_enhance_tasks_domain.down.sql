DROP INDEX IF EXISTS idx_tasks_overdue;

ALTER TABLE tasks
    DROP COLUMN IF EXISTS reminder_sent_at,
    DROP COLUMN IF EXISTS due_at,
    DROP COLUMN IF EXISTS version;
