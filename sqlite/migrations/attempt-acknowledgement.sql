BEGIN IMMEDIATE;

CREATE TEMP TABLE attempt_exit_check (consistent INTEGER NOT NULL CHECK(consistent=1));
INSERT OR ROLLBACK INTO attempt_exit_check
SELECT NOT EXISTS (
  SELECT 1 FROM frame_attempts
  WHERE NOT CASE state
    WHEN 'approved' THEN proof IS NULL
    WHEN 'handoff' THEN typeof(proof)='blob' AND length(proof)>0
    WHEN 'released' THEN typeof(proof)='blob' AND length(proof)>0
    ELSE 0
  END
);
DROP TABLE attempt_exit_check;
ALTER TABLE frame_attempts ADD COLUMN acknowledged INTEGER NOT NULL DEFAULT 0
  CHECK(acknowledged IN (0,1) AND (acknowledged=0 OR proof IS NOT NULL));
UPDATE frame_attempts SET acknowledged=1 WHERE state='released';
DROP INDEX frame_attempts_by_state;
ALTER TABLE frame_attempts DROP COLUMN state;

COMMIT;
