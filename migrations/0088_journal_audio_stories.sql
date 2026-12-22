-- A queued request or an uncollected result is encrypted with a different
-- purpose binding. A running job retains neither the manuscript nor a script.
CREATE TABLE journal_audio_stories (
 app_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'journal',
 owner_key_id VARCHAR(512) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 attested_key_id VARCHAR(512) CHARACTER SET ascii COLLATE ascii_bin NULL,
 request_id CHAR(36) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 request_digest BINARY(32) NULL,
 state VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 problem VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
 created_at DATETIME(6) NOT NULL,
 expires_at DATETIME(6) NOT NULL,
 lease_until DATETIME(6) NULL,
 ciphertext LONGBLOB NULL,
 nonce VARBINARY(12) NULL,
 PRIMARY KEY (owner_key_id, request_id),
 KEY audio_story_queue (state, created_at),
 KEY audio_story_expiry (expires_at),
 CONSTRAINT audio_story_owner_fk FOREIGN KEY (app_id,attested_key_id) REFERENCES app_attest_keys(app_id,key_id) ON DELETE CASCADE,
 CHECK (app_id = 'journal'),
 CHECK ((attested_key_id IS NOT NULL AND attested_key_id = owner_key_id)
    OR (attested_key_id IS NULL AND LEFT(owner_key_id,10) = 'simulator_')),
 CHECK (state IN ('queued','running','succeeded','failed','cancelled')),
 CHECK ((state IN ('queued','succeeded') AND ciphertext IS NOT NULL AND nonce IS NOT NULL) OR
        (state NOT IN ('queued','succeeded') AND ciphertext IS NULL AND nonce IS NULL))
) ENGINE=InnoDB;
