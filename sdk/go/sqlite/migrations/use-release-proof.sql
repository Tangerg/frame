BEGIN IMMEDIATE;

-- Discard the old state only if every row agrees with its original evidence.
CREATE TEMP TABLE use_release_check (consistent INTEGER NOT NULL CHECK(consistent=1));
INSERT OR ROLLBACK INTO use_release_check
SELECT NOT EXISTS (
  SELECT 1 FROM frame_use_approvals
  WHERE NOT CASE state
    WHEN 'approved' THEN proof IS NULL
    WHEN 'released' THEN typeof(proof)='blob' AND length(proof)>0
    ELSE 0
  END
);
DROP TABLE use_release_check;
DROP INDEX frame_use_approvals_by_state;
ALTER TABLE frame_use_approvals DROP COLUMN state;

COMMIT;
