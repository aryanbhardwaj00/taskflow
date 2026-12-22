ALTER TABLE tasks
    ADD COLUMN IF NOT EXISTS version INT NOT NULL DEFAULT 1,
    ADD COLUMN IF NOT EXISTS due_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS reminder_sent_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS idx_tasks_overdue
    ON tasks(due_at)
    WHERE due_at IS NOT NULL AND reminder_sent_at IS NULL AND status <> 'done';
