Release keys: every `*.pub` file here is a minisign public key (Ed25519) that `hop-agent update` and `hop-server update` accept a release's `SHA256SUMS.minisig` from. They are compiled in.

To replace a key: add the new one here and release; sign the release after that with the new key; remove the old one later. See docs/wiki/decisions/update-signing.md.
