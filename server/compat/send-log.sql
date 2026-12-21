.bail on
.headers on
.mode csv
PRAGMA query_only = ON;

-- Both parameters are file paths. Fail on unreadable inputs instead of silently
-- treating a missing file as an empty client log.
WITH input AS MATERIALIZED (
  SELECT trim(CAST(readfile(@environment) AS TEXT), char(13,10,32,9)) AS environment,
         trim(CAST(readfile(@log) AS TEXT), char(13,10,32,9)) AS lines
), entries AS (
  SELECT j.key AS ordinal, j.value ->> 'at' AS at_ms, j.value ->> 'stage' AS stage,
         j.value ->> 'threadId' AS tid, j.value ->> 'messageId' AS mid,
         j.value ->> 'commandId' AS cmd, j.value ->> 'sequence' AS seq,
         j.value ->> 'mode' AS mode, j.value ->> 'reason' AS reason,
         j.value ->> 'attachmentCount' AS files,
         j.value ->> '$.connection.phase' AS phase,
         j.value ->> '$.connection.generation' AS generation,
         j.value ->> '$.connection.disconnectedAt' AS disconnected_at
  FROM input, json_each(CASE WHEN environment > '' AND lines IS NOT NULL
    THEN '[' || replace(lines, char(10), ',') || ']' ELSE 'invalid input' END) j
  WHERE j.value ->> 'v' = 1 AND j.value ->> 'environmentId' = environment
), sends AS MATERIALIZED (
  SELECT tid, mid, cmd, min(at_ms) AS first_ms,
         group_concat(stage, '>' ORDER BY ordinal) AS stages,
         group_concat(CASE WHEN phase IN ('available','offline','connecting','backoff','connected','blocked')
                           AND typeof(generation) = 'integer' THEN phase || ':' || generation ELSE '?' END,
                      '>' ORDER BY ordinal) AS connections,
         max(disconnected_at) FILTER (WHERE typeof(disconnected_at) = 'integer') AS last_disconnect_ms,
         group_concat(reason, '>' ORDER BY ordinal) FILTER (WHERE reason IN
           ('timeout','transport','interrupted','denied','refused','unknown')) AS reasons,
         group_concat(DISTINCT mode) FILTER (WHERE mode IN ('auto','start','queue','steer','restart')) AS modes,
         max(files) FILTER (WHERE typeof(files) = 'integer' AND files >= 0) AS attachments,
         max(stage IN ('dispatch','ack')) AS attempted,
         max(stage = 'ack') AS ack,
         max(stage = 'reconciled') AS reconciled,
         max(ordinal) FILTER (WHERE stage = 'rejected') AS rejection,
         max(ordinal) FILTER (WHERE stage IN ('bootstrap','dispatch','unconfirmed')) AS attempt,
         max(seq) FILTER (WHERE stage = 'ack' AND typeof(seq) = 'integer') AS ack_seq
  FROM entries
  WHERE stage IN ('intent','queued','local_failed','prepare','bootstrap','dispatch','ack',
                  'rejected','unconfirmed','prepare_failed','reconciled','retry','edit','cancelled')
    AND length(tid) BETWEEN 1 AND 256 AND tid NOT GLOB '*[^a-zA-Z0-9_.:@-]*'
    AND length(mid) BETWEEN 1 AND 256 AND mid NOT GLOB '*[^a-zA-Z0-9_.:@-]*'
    AND length(cmd) BETWEEN 1 AND 256 AND cmd NOT GLOB '*[^a-zA-Z0-9_.:@-]*'
    AND typeof(at_ms) = 'integer'
  GROUP BY tid, mid, cmd
), threads AS MATERIALIZED (SELECT DISTINCT tid FROM sends),
-- Walk each relevant thread array once, even for repeated sends to that thread.
messages AS MATERIALIZED (
  SELECT tid, m.value ->> 'id' AS mid, m.value ->> 'runId' AS rid
  FROM threads CROSS JOIN records r CROSS JOIN json_each(r.body, '$.messages') m
  WHERE r.kind = 'thread' AND r.id = tid AND m.value ->> 'role' = 'user'
), runs AS MATERIALIZED (
  SELECT tid, x.value ->> 'id' AS rid, x.value ->> 'status' AS status
  FROM threads CROSS JOIN records r CROSS JOIN json_each(r.body, '$.runs') x
  WHERE r.kind = 'thread' AND r.id = tid
), steers AS MATERIALIZED (
  SELECT tid, i.value ->> 'messageId' AS mid, i.value ->> 'status' AS status
  FROM threads CROSS JOIN records r CROSS JOIN json_each(r.body, '$.turnItems') i
  WHERE r.kind = 'thread' AND r.id = tid
    AND i.value ->> 'inputIntent' IN ('steer','promoted_queued_to_steer')
), evidence AS (
  SELECT s.*, c.id IS NOT NULL AS bootstrapped, b.id IS NOT NULL AS committed,
         CASE WHEN json_type(b.result, '$.sequence') = 'integer' THEN b.result ->> 'sequence' END AS receipt_seq
  FROM sends s LEFT JOIN receipts b ON b.id = s.cmd
               LEFT JOIN receipts c ON c.id = s.cmd || ':create'
)
SELECT first_ms, s.tid AS thread_id, s.mid AS message_id, cmd AS command_id, stages,
       connections, last_disconnect_ms, modes, attachments, reasons,
       CASE WHEN committed AND ack THEN 'committed_ack'
            WHEN committed AND reconciled THEN 'committed_reconciled'
            WHEN committed THEN 'committed_no_client_ack'
            WHEN ack OR reconciled THEN 'client_confirmed_receipt_missing'
            WHEN rejection > coalesce(attempt, -1) THEN 'rejected'
            WHEN attempted THEN 'missing_receipt'
            ELSE 'dispatch_unobserved' END AS send,
       bootstrapped AS create_receipt, ack_seq, receipt_seq,
       -- The sequence is a transaction watermark. Only count a matching message.
       EXISTS (SELECT 1 FROM events e
               WHERE e.sequence IN (coalesce(receipt_seq, ack_seq), coalesce(receipt_seq, ack_seq)-1)
                 AND e.thread_id = s.tid AND e.kind = 'domain'
                 AND ((e.body ->> 'type' = 'message.updated' AND e.body ->> '$.payload.id' = s.mid)
                   OR (e.body ->> 'type' = 'turn-item.updated' AND e.body ->> '$.payload.messageId' = s.mid)))
         AS event_at_seq_or_previous,
       m.mid IS NOT NULL AS projected,
       CASE WHEN r.status IN ('queued','preparing','starting','running','waiting','completed',
                              'failed','interrupted','cancelled','canceled') THEN r.status
            ELSE 'unobserved' END AS run_status,
       CASE WHEN i.status IN ('pending','completed','failed') THEN i.status
            ELSE 'unobserved' END AS steer_status
FROM evidence s LEFT JOIN messages m ON m.tid = s.tid AND m.mid = s.mid
                LEFT JOIN runs r ON r.tid = s.tid AND r.rid = m.rid
                LEFT JOIN steers i ON i.tid = s.tid AND i.mid = s.mid
ORDER BY first_ms, cmd;
