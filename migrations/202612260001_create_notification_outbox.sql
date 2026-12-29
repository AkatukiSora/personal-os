-- Notification state and delivery outbox are additive; source and planning rows remain owned by their migrations.
CREATE TABLE public.notification_control (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
    paused boolean NOT NULL DEFAULT true,
    scan_source_id uuid,
    scan_calendar_id text,
    scan_occurrence_id text,
    last_scan_completed_at timestamptz,
    scan_has_more boolean NOT NULL DEFAULT false,
    last_scan_result text NOT NULL DEFAULT 'never' CHECK (last_scan_result IN ('never', 'ok', 'failed')),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK (
        (scan_source_id IS NULL AND scan_calendar_id IS NULL AND scan_occurrence_id IS NULL)
        OR (scan_source_id IS NOT NULL AND scan_calendar_id IS NOT NULL AND scan_occurrence_id IS NOT NULL
            AND scan_calendar_id <> '' AND octet_length(scan_calendar_id) <= 2048
            AND scan_occurrence_id <> '' AND octet_length(scan_occurrence_id) <= 1024)
    )
);

INSERT INTO public.notification_control (singleton) VALUES (true);

CREATE TABLE public.notifications (
    id uuid PRIMARY KEY,
    source_id uuid NOT NULL,
    calendar_id text NOT NULL CHECK (calendar_id <> '' AND octet_length(calendar_id) <= 2048),
    occurrence_id text NOT NULL CHECK (occurrence_id <> '' AND octet_length(occurrence_id) <= 1024),
    stage text NOT NULL CHECK (stage IN ('preparation', 'departure', 'event_start')),
    plan_revision bigint NOT NULL DEFAULT 1 CHECK (plan_revision >= 1),
    due_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    plan_state text NOT NULL CHECK (plan_state IN ('active', 'blocked', 'cancelled')),
    blocked_reason text CHECK (blocked_reason IS NULL OR blocked_reason IN (
        'source_unavailable', 'calendar_unselected', 'lookup_unknown', 'stale',
        'future_confirmation', 'generation_mismatch', 'needs_input'
    )),
    response text NOT NULL DEFAULT 'none' CHECK (response IN ('none', 'seen', 'preparing', 'departed', 'skip')),
    response_revision bigint NOT NULL DEFAULT 0 CHECK (response_revision >= 0),
    snooze_sequence smallint NOT NULL DEFAULT 0 CHECK (snooze_sequence BETWEEN 0 AND 10),
    restore_suppressed boolean NOT NULL DEFAULT false,
    last_action text CHECK (last_action IS NULL OR last_action IN ('seen', 'preparing', 'departed', 'skip', 'snooze')),
    last_action_response_revision bigint CHECK (last_action_response_revision IS NULL OR last_action_response_revision >= 0),
    last_action_plan_revision bigint CHECK (last_action_plan_revision IS NULL OR last_action_plan_revision >= 1),
    last_action_delivery_sequence integer CHECK (last_action_delivery_sequence IS NULL OR last_action_delivery_sequence >= 0),
    updated_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (source_id, calendar_id, occurrence_id)
        REFERENCES public.calendar_occurrences (source_id, calendar_id, occurrence_id) ON DELETE CASCADE,
    UNIQUE (source_id, calendar_id, occurrence_id, stage),
    CHECK (due_at < expires_at),
    CHECK ((plan_state = 'blocked') = (blocked_reason IS NOT NULL)),
    CHECK (
        (last_action IS NULL AND last_action_response_revision IS NULL AND last_action_plan_revision IS NULL AND last_action_delivery_sequence IS NULL)
        OR (last_action IS NOT NULL AND last_action_response_revision IS NOT NULL AND last_action_plan_revision IS NOT NULL AND last_action_delivery_sequence IS NOT NULL)
    ),
    CHECK ((last_action IS NULL AND response_revision = 0) OR
        (last_action IS NOT NULL AND last_action_response_revision = response_revision - 1))
);

CREATE INDEX notifications_occurrence_order_idx
    ON public.notifications (source_id, calendar_id, occurrence_id, stage);
CREATE INDEX notifications_due_idx
    ON public.notifications (due_at, id) WHERE plan_state = 'active' AND response = 'none';

CREATE TABLE public.notification_deliveries (
    id uuid PRIMARY KEY,
    notification_id uuid NOT NULL REFERENCES public.notifications (id) ON DELETE CASCADE,
    sequence integer NOT NULL CHECK (sequence >= 0),
    plan_revision bigint NOT NULL CHECK (plan_revision >= 1),
    due_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    state text NOT NULL CHECK (state IN ('pending', 'sending', 'retry_wait', 'delivered', 'unknown', 'failed', 'expired', 'cancelled')),
    attempt_count smallint NOT NULL DEFAULT 0 CHECK (attempt_count BETWEEN 0 AND 3),
    next_attempt_at timestamptz,
    attempt_token uuid,
    started_at timestamptz,
    finished_at timestamptz,
    last_result text CHECK (last_result IS NULL OR last_result IN (
        'accepted', 'pre_send_failure', 'rate_limited', 'rejected', 'ambiguous', 'exhausted',
        'deadline', 'source_cancelled', 'stage_removed', 'user_response', 'restore_reconciliation'
    )),
    upstream_status integer CHECK (upstream_status IS NULL OR upstream_status BETWEEN 100 AND 599),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (notification_id, sequence),
    CHECK (due_at < expires_at),
    CHECK (
        (state = 'pending' AND attempt_token IS NULL AND started_at IS NULL AND finished_at IS NULL AND next_attempt_at IS NULL)
        OR (state = 'retry_wait' AND attempt_count BETWEEN 1 AND 2 AND attempt_token IS NULL AND started_at IS NULL AND finished_at IS NULL AND next_attempt_at IS NOT NULL)
        OR (state = 'sending' AND attempt_count BETWEEN 1 AND 3 AND attempt_token IS NOT NULL AND started_at IS NOT NULL AND finished_at IS NULL AND next_attempt_at IS NULL)
        OR (state IN ('delivered', 'unknown', 'failed', 'expired', 'cancelled')
            AND attempt_token IS NULL AND finished_at IS NOT NULL AND next_attempt_at IS NULL)
    )
);

CREATE INDEX notification_deliveries_due_idx
    ON public.notification_deliveries (next_attempt_at, due_at, id)
    WHERE state IN ('pending', 'retry_wait');

GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE
    public.notification_control,
    public.notifications,
    public.notification_deliveries
TO personal_os_runtime;
