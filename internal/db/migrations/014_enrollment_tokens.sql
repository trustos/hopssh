-- Enrollment tokens and bundle links live apart from nodes. Until now Add
-- Node and a new bundle each wrote a node at once, with an address, and the
-- row stayed when no device came: every click took an address and left a
-- "pending" node behind (docs/wiki/open-questions.md, 2026-12-02). Now a
-- node is written only when a device joins, in the transaction that uses
-- its token (NodeStore.CreateEnrolled); the token's id becomes the node's.
--
-- token_hash is the SHA-256 of the secret. kind is 'token' (hop-agent
-- enroll --token) or 'bundle' (a download link). A token goes when it is
-- used, revoked, expired (deleted hourly) or its network is deleted.

CREATE TABLE enrollment_tokens (
    id          TEXT PRIMARY KEY,
    token_hash  TEXT NOT NULL UNIQUE,
    kind        TEXT NOT NULL CHECK (kind IN ('token', 'bundle')),
    network_id  TEXT NOT NULL REFERENCES networks(id) ON DELETE CASCADE,
    created_by  TEXT NOT NULL REFERENCES users(id),
    created_at  INTEGER NOT NULL DEFAULT (unixepoch()),
    expires_at  INTEGER NOT NULL
);
CREATE INDEX idx_enrollment_tokens_network ON enrollment_tokens(network_id, expires_at);
CREATE INDEX idx_enrollment_tokens_expires ON enrollment_tokens(expires_at);

-- Tokens still usable keep working, under the id of the row they belonged
-- to. One without a known creator cannot be checked at use (mayStillEnroll)
-- and is dropped; so is one whose network is gone (servers before v0.11.27
-- ran without foreign keys and could leave such rows).
INSERT INTO enrollment_tokens (id, token_hash, kind, network_id, created_by, created_at, expires_at)
SELECT id, enrollment_token, 'token', network_id, created_by, created_at, enrollment_expires_at
FROM nodes
WHERE status = 'pending'
  AND enrollment_token IS NOT NULL
  AND enrollment_expires_at > unixepoch()
  AND created_by IN (SELECT id FROM users)
  AND network_id IN (SELECT id FROM networks)
  AND (nebula_cert IS NULL OR length(nebula_cert) = 0);

INSERT INTO enrollment_tokens (id, token_hash, kind, network_id, created_by, created_at, expires_at)
SELECT n.id, b.download_token, 'bundle', n.network_id, n.created_by, b.created_at, b.expires_at
FROM enrollment_bundles b JOIN nodes n ON n.id = b.node_id
WHERE b.downloaded = 0
  AND b.expires_at > unixepoch()
  AND n.created_by IN (SELECT id FROM users)
  AND n.network_id IN (SELECT id FROM networks);

-- The rows no device ever got a certificate for: pending nodes without one,
-- and the nodes of bundles not downloaded (the bundle is the only way out
-- for their certificate). Their addresses are free again and their
-- certificate rows go: nothing out there holds them.
CREATE TEMP TABLE unused_nodes AS
SELECT id, network_id, nebula_ip FROM nodes
WHERE status = 'pending' AND (nebula_cert IS NULL OR length(nebula_cert) = 0)
UNION
SELECT n.id, n.network_id, n.nebula_ip FROM nodes n
WHERE n.id IN (SELECT node_id FROM enrollment_bundles WHERE downloaded = 0);

DELETE FROM nodes WHERE id IN (SELECT id FROM unused_nodes);
DELETE FROM released_node_ips
WHERE EXISTS (SELECT 1 FROM unused_nodes u
              WHERE u.network_id = released_node_ips.network_id AND u.nebula_ip = released_node_ips.nebula_ip);
DELETE FROM node_certs WHERE node_id IN (SELECT id FROM unused_nodes);
DROP TABLE unused_nodes;

DROP TABLE enrollment_bundles;
