-- +goose Up
-- The llm section's gemini became a map of Gemini providers by name, as
-- openai is: the one provider of the settings saved before is the provider
-- named gemini, which modules name already.
--
-- module_settings is append-only, and this is the only time revisions
-- already saved are rewritten: every revision of the section, so that one
-- restored in the panel or by otogi settings revert can be read. A
-- revision's by and at stay as they were, and the settings as saved stay in
-- its system.reconfigured record. Only the old shape has a string api_key
-- right under gemini.
UPDATE module_settings
SET settings = json_set(settings, '$.gemini', json_object('gemini', json_extract(settings, '$.gemini')))
WHERE module = 'system:llm' AND json_type(settings, '$.gemini.api_key') = 'text';
