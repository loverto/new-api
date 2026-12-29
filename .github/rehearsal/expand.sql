-- One-way, additive expansion for a pristine rc.53 PostgreSQL schema.
-- An existing object or a busy table aborts the whole transaction.
BEGIN;
SET LOCAL statement_timeout = '2s';
SET LOCAL lock_timeout = '200ms';
SET LOCAL idle_in_transaction_session_timeout = '5s';
CREATE TABLE public.token_quota_events (
    id bigserial PRIMARY KEY,
    token_id bigint NOT NULL,
    occurred_at bigint NOT NULL,
    amount bigint NOT NULL
);
CREATE INDEX idx_token_quota_events_token_window
    ON public.token_quota_events (token_id, occurred_at);
CREATE INDEX idx_token_quota_events_occurred_at
    ON public.token_quota_events (occurred_at);
LOCK TABLE public.tokens, public.midjourneys IN ACCESS EXCLUSIVE MODE NOWAIT;
ALTER TABLE public.tokens ADD COLUMN rolling_limits text;
ALTER TABLE public.midjourneys ADD COLUMN token_quota_event_id bigint;
COMMIT;
