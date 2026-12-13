-- Exit nodes (docs/wiki/decisions/exit-nodes.md). exit_offer: an admin offered
-- the node as an exit. exit_via: the node this one sends its internet traffic
-- through; no foreign key, so a deleted exit leaves the choice in place and the
-- device keeps its traffic blocked ("gone") until someone changes it.
-- exit_set_at: when that choice was made (unix milliseconds, of the device's
-- clock or the server's); the later one wins between the dashboard and the
-- device. exit_report: the exit part of the node's last heartbeat, JSON.
-- cert_unsafe: the unsafe networks of the cert last issued to the node, comma
-- separated, so the server knows when an offer needs a new cert.
ALTER TABLE nodes ADD COLUMN exit_offer INTEGER NOT NULL DEFAULT 0;
ALTER TABLE nodes ADD COLUMN exit_via TEXT;
ALTER TABLE nodes ADD COLUMN exit_set_at INTEGER;
ALTER TABLE nodes ADD COLUMN exit_report TEXT;
ALTER TABLE nodes ADD COLUMN cert_unsafe TEXT NOT NULL DEFAULT '';
