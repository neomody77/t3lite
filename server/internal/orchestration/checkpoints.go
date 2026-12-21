package orchestration

// These names identify persisted legacy data. The engine preserves it but never
// queues, executes, recovers or rewrites Git checkpoint work.
const CheckpointAfterEffectKind = "checkpoint-after"
const CheckpointRunRecordKind = "checkpoint-run"
