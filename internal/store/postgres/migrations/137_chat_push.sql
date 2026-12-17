-- Chats background runs notify through the channel push devices: chat_waiting
-- (a question or command approval waits for the person) and chat_answer (a
-- run finished or failed). Devices already set up get both, like every kind
-- a new device starts with.
ALTER TABLE ${TABLE_PREFIX}channel_push_subscriptions
    ALTER COLUMN kinds SET DEFAULT '["approval","mention","dm","answer","chat_waiting","chat_answer"]';
UPDATE ${TABLE_PREFIX}channel_push_subscriptions
    SET kinds = kinds || '["chat_waiting","chat_answer"]'::jsonb
    WHERE NOT kinds @> '["chat_waiting"]'::jsonb AND NOT kinds @> '["chat_answer"]'::jsonb;
