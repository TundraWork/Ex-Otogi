-- +goose Up
-- The llm section became the models section, which also sets the providers
-- of decision models, and the decision module's TypeSafe settings became
-- the provider named typesafe there, which the module names.
--
-- module_settings is append-only, and this, like 00008, rewrites revisions
-- already saved: every revision of the section takes its new name, and
-- every revision of the decision module that has jev asks the provider,
-- so that one restored in the panel or by otogi settings revert can be
-- read. A revision's by and at stay as they were.

-- 1. The section, and the model lists kept for it, take the new name.
UPDATE module_settings SET module = 'system:models' WHERE module = 'system:llm';
UPDATE kv SET module = 'system:models' WHERE module = 'system:llm';

-- 2. The key and endpoint of the decision module's latest revision become
-- the provider named typesafe, in a new revision of the section (its first
-- when it was never saved), only while the module is on: the section has
-- to build for the process to start, and a module that is off may name a
-- key that is set nowhere. The endpoint was the decision call's; the
-- provider's is the API's root, without /systemone (or a trailing /). Nothing
-- is added when another provider already has the name: the module then does
-- not start, saying why, until it names a provider of decisions.
WITH d AS (
    SELECT enabled,
           json_type(settings, '$.jev.api_key') AS key_type,
           json_extract(settings, '$.jev.api_key') AS api_key,
           rtrim(COALESCE(json_extract(settings, '$.jev.base_url'), ''), '/') AS url
    FROM module_settings
    WHERE module = 'decision'
    ORDER BY revision DESC
    LIMIT 1
), m AS (
    SELECT revision, enabled, settings
    FROM module_settings
    WHERE module = 'system:models'
    ORDER BY revision DESC
    LIMIT 1
)
INSERT INTO module_settings (module, revision, enabled, settings, by, at)
SELECT 'system:models',
       COALESCE((SELECT revision FROM m), 0) + 1,
       COALESCE((SELECT enabled FROM m), 0),
       json_set(COALESCE((SELECT settings FROM m), '{}'), '$.typesafe', json_object('typesafe', CASE
           WHEN d.url = '' THEN json_object('api_key', d.api_key)
           WHEN d.url LIKE '%/systemone' THEN json_object('api_key', d.api_key, 'base_url', substr(d.url, 1, length(d.url) - length('/systemone')))
           ELSE json_object('api_key', d.api_key, 'base_url', d.url)
       END)),
       'migration 00009',
       CAST((julianday('now') - 2440587.5) * 86400000 AS INTEGER)
FROM d
WHERE d.enabled
  AND d.key_type = 'text'
  AND NOT EXISTS (
      SELECT 1 FROM m
      WHERE json_type(m.settings, '$.gemini.typesafe') IS NOT NULL OR json_type(m.settings, '$.openai.typesafe') IS NOT NULL);

-- 3. Every revision of the decision module that has jev has one step, the
-- provider with jev's model (jev-latest, its default, when unset), and
-- jev's timeout when set.
UPDATE module_settings
SET settings = CASE
    WHEN COALESCE(json_extract(settings, '$.jev.timeout'), '') = '' THEN
        json_object('steps', json_array(json_object('provider', 'typesafe',
            'model', COALESCE(NULLIF(json_extract(settings, '$.jev.model'), ''), 'jev-latest'))))
    ELSE
        json_object('steps', json_array(json_object('provider', 'typesafe',
            'model', COALESCE(NULLIF(json_extract(settings, '$.jev.model'), ''), 'jev-latest'))),
                    'timeout', json_extract(settings, '$.jev.timeout'))
END
WHERE module = 'decision' AND json_type(settings, '$.jev') = 'object';
