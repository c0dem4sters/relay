-- Demo seed for LOCAL / DEV ONLY. Inserts one tenant and one API key so the
-- smoke test can authenticate. This is DATA, not schema: it is applied by the
-- compose `seed` service after `goose up`, never as a goose migration.
--
-- SECURITY: the api_keys row stores ONLY the SHA-256 hex hash of the demo key,
-- exactly as internal/httpapi/auth.go HashAPIKey() computes it -- never the
-- plaintext. Demo key plaintext (safe to publish, local-only): relay_demo_key_local_only
--   printf '%s' 'relay_demo_key_local_only' | sha256sum
--   => 0f6ffd97c912c6221cabbcfb1ef3e7cfd7b3351095f9c034d32f40929b226410
-- Never use this tenant, key, or hash in production.
--
-- Both inserts are idempotent (fixed tenant id + ON CONFLICT) so re-seeding a
-- persistent volume is a no-op.

INSERT INTO tenants (id, name)
VALUES ('00000000-0000-0000-0000-000000000001', 'demo-tenant')
ON CONFLICT (id) DO NOTHING;

INSERT INTO api_keys (tenant_id, key_hash)
VALUES (
    '00000000-0000-0000-0000-000000000001',
    '0f6ffd97c912c6221cabbcfb1ef3e7cfd7b3351095f9c034d32f40929b226410'
)
ON CONFLICT (key_hash) DO NOTHING;
