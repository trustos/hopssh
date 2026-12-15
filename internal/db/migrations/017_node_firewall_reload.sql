-- Why the device's last in-place reload of its config did not run (a firewall
-- or blocklist change, or the switch "Block incoming"), as the device reports it
-- (fwpolicy.Ack.ReloadError). Kept apart from error, which is the policy's
-- refusal: a device can refuse no policy and still fail a reload. A device that
-- sends no report has none, so a heartbeat without one clears it.
ALTER TABLE node_firewall ADD COLUMN reload_error TEXT NOT NULL DEFAULT '';
