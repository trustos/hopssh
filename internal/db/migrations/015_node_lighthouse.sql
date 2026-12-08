-- Whether each device reaches its network's lighthouse, as it last said
-- (internal/client/reach.go): 'reached', 'connecting' or 'unreachable', and
-- since when (unix seconds, the device's clock). It comes with the peer
-- counts: a heartbeat that has them and no report (an agent before v0.11.36)
-- clears it, one without them (a proxy beat) keeps it.
ALTER TABLE nodes ADD COLUMN lighthouse_state TEXT;
ALTER TABLE nodes ADD COLUMN lighthouse_since INTEGER;
