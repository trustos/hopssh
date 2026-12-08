-- name: InsertNode :exec
INSERT INTO nodes (id, network_id, hostname, os, arch, nebula_cert, nebula_key, nebula_ip, agent_token, enrollment_token, enrollment_expires_at, node_type, dns_name, status)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetNodeByID :one
SELECT id, network_id, hostname, os, arch, nebula_cert, nebula_key, nebula_ip,
       agent_token, enrollment_token, agent_real_ip, node_type, exposed_ports,
       dns_name, capabilities, status, last_seen_at, created_at, agent_version
FROM nodes WHERE id = ?;

-- name: ListNodesForNetwork :many
SELECT id, network_id, hostname, os, arch, nebula_ip, agent_real_ip, node_type,
       exposed_ports, dns_name, capabilities, status, last_seen_at, created_at,
       peers_direct, peers_relayed, peers_reported_at, peer_state, agent_version,
       lighthouse_state, lighthouse_since
FROM nodes WHERE network_id = ? ORDER BY created_at ASC, rowid ASC;

-- name: ListNodesForNetworkByType :many
SELECT id, network_id, hostname, os, arch, nebula_ip, agent_real_ip, node_type,
       exposed_ports, dns_name, capabilities, status, last_seen_at, created_at,
       peers_direct, peers_relayed, peers_reported_at, peer_state, agent_version,
       lighthouse_state, lighthouse_since
FROM nodes WHERE network_id = ? AND node_type = ? ORDER BY created_at ASC, rowid ASC;

-- name: CountNodesForNetwork :one
SELECT COUNT(*) FROM nodes WHERE network_id = ?;

-- name: ListNodeIPsForNetwork :many
SELECT nebula_ip FROM nodes WHERE network_id = ? AND nebula_ip IS NOT NULL;

-- name: CompleteEnrollment :exec
UPDATE nodes SET nebula_cert = ?, nebula_key = ?, hostname = ?, os = ?, arch = ?,
status = 'enrolled'
WHERE id = ?;

-- name: UpdateNodeCert :exec
UPDATE nodes SET nebula_cert = ?, nebula_key = ? WHERE id = ?;

-- name: UpdateNodeStatus :exec
UPDATE nodes SET status = ? WHERE id = ?;

-- name: UpdateNodeLastSeen :exec
UPDATE nodes SET last_seen_at = unixepoch(), status = 'online' WHERE id = ?;

-- name: UpdateNodeAgentRealIP :exec
UPDATE nodes SET agent_real_ip = ? WHERE id = ?;

-- name: HeartbeatNode :exec
UPDATE nodes
SET last_seen_at = unixepoch(),
    status = 'online',
    agent_real_ip = COALESCE(NULLIF(CAST(sqlc.arg('agent_real_ip') AS TEXT), ''), agent_real_ip),
    peers_direct = COALESCE(sqlc.narg('peers_direct'), peers_direct),
    peers_relayed = COALESCE(sqlc.narg('peers_relayed'), peers_relayed),
    peer_state = COALESCE(sqlc.narg('peer_state'), peer_state),
    agent_version = COALESCE(sqlc.narg('agent_version'), agent_version),
    peers_reported_at = CASE
        WHEN sqlc.narg('peers_direct') IS NOT NULL
             OR sqlc.narg('peers_relayed') IS NOT NULL
             OR sqlc.narg('peer_state') IS NOT NULL
        THEN unixepoch()
        ELSE peers_reported_at
    END,
    -- With the peers, or not at all (migration 015).
    lighthouse_state = CASE
        WHEN sqlc.narg('peers_direct') IS NOT NULL THEN sqlc.narg('lighthouse_state')
        ELSE lighthouse_state
    END,
    lighthouse_since = CASE
        WHEN sqlc.narg('peers_direct') IS NOT NULL THEN sqlc.narg('lighthouse_since')
        ELSE lighthouse_since
    END
WHERE id = sqlc.arg('id');

-- name: UpdateNodeExposedPorts :exec
UPDATE nodes SET exposed_ports = ? WHERE id = ?;

-- name: UpdateNodeDNSName :exec
UPDATE nodes SET dns_name = ? WHERE id = ?;

-- name: RenameNode :exec
UPDATE nodes SET dns_name = ?, hostname = ? WHERE id = ?;

-- name: UpdateNodeCapabilities :exec
UPDATE nodes SET capabilities = ? WHERE id = ?;

-- name: UpdateNodeRoutes :exec
UPDATE nodes SET routes = ? WHERE id = ?;

-- name: GetNodeRoutes :one
SELECT routes FROM nodes WHERE id = ?;

-- name: DeleteNode :exec
DELETE FROM nodes WHERE id = ?;

-- name: DeleteNodesForNetwork :exec
DELETE FROM nodes WHERE network_id = ?;

-- name: MaxLastSeenForNetwork :one
SELECT MAX(last_seen_at) FROM nodes
WHERE network_id = ? AND status != 'pending';

-- name: CountNonPendingNodesForNetwork :one
SELECT COUNT(*) FROM nodes
WHERE network_id = ? AND status != 'pending';

-- name: ListNodeDNSEntries :many
SELECT hostname, dns_name, nebula_ip FROM nodes
WHERE network_id = ? AND nebula_ip IS NOT NULL AND status != 'pending'
ORDER BY hostname;
