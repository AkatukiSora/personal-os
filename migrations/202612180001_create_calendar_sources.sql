-- Calendar source storage is additive; the existing Capture schema is unchanged.
CREATE TABLE public.external_sources (
    id uuid PRIMARY KEY,
    kind text NOT NULL CHECK (kind = 'google_calendar'),
    label text NOT NULL CHECK (char_length(label) BETWEEN 1 AND 100),
    account_key text,
    connection_state text NOT NULL DEFAULT 'disconnected'
        CHECK (connection_state IN ('disconnected', 'connected', 'reauth_required')),
    enabled boolean NOT NULL DEFAULT false,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
    auth_epoch bigint NOT NULL DEFAULT 0 CHECK (auth_epoch >= 0),
    catalog_page_token text CHECK (catalog_page_token IS NULL OR octet_length(catalog_page_token) <= 8192),
    catalog_sweep_started_at timestamptz,
    catalog_sweep_ended_at timestamptz,
    calendar_cursor text CHECK (calendar_cursor IS NULL OR octet_length(calendar_cursor) <= 2048),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (kind, account_key),
    UNIQUE (id, auth_epoch),
    CHECK (account_key IS NULL OR (account_key <> '' AND octet_length(account_key) <= 2048)),
    CHECK (catalog_sweep_ended_at IS NULL OR catalog_sweep_started_at IS NULL OR catalog_sweep_ended_at >= catalog_sweep_started_at)
);

CREATE TABLE public.source_credentials (
    source_id uuid PRIMARY KEY,
    key_id text NOT NULL CHECK (key_id ~ '^[A-Za-z0-9_-]{1,64}$'),
    ciphertext bytea NOT NULL CHECK (octet_length(ciphertext) >= 29),
    auth_epoch bigint NOT NULL CHECK (auth_epoch >= 0),
    updated_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (source_id, auth_epoch) REFERENCES public.external_sources(id, auth_epoch) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED
);

CREATE TABLE public.source_calendars (
    source_id uuid NOT NULL REFERENCES public.external_sources(id) ON DELETE CASCADE,
    calendar_id text NOT NULL CHECK (calendar_id <> '' AND octet_length(calendar_id) <= 2048),
    name text CHECK (name IS NULL OR octet_length(name) <= 1024),
    time_zone text,
    access_role text NOT NULL CHECK (access_role IN ('owner', 'writer', 'reader', 'freeBusyReader')),
    selected boolean NOT NULL DEFAULT false,
    catalog_seen_at timestamptz,
    last_full_sweep_at timestamptz,
    last_seen_generation bigint CHECK (last_seen_generation IS NULL OR last_seen_generation >= 0),
    PRIMARY KEY (source_id, calendar_id)
);

CREATE TABLE public.source_status (
    source_id uuid NOT NULL REFERENCES public.external_sources(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('catalog', 'events')),
    calendar_id text NOT NULL DEFAULT '',
    generation bigint NOT NULL DEFAULT 0 CHECK (generation >= 0),
    started_at timestamptz,
    completed_at timestamptz,
    last_success_at timestamptz,
    outcome text NOT NULL DEFAULT 'never' CHECK (outcome IN ('never', 'running', 'success', 'partial', 'failed')),
    error_code text CHECK (error_code IS NULL OR error_code IN (
        'unauthorized', 'forbidden', 'not_found', 'rate_limited', 'timeout', 'upstream',
        'invalid', 'budget', 'interrupted', 'credential_error'
    )),
    candidates_truncated boolean NOT NULL DEFAULT false,
    recheck_truncated boolean NOT NULL DEFAULT false,
    recheck_cursor text CHECK (recheck_cursor IS NULL OR octet_length(recheck_cursor) <= 1024),
    revision bigint NOT NULL CHECK (revision >= 1),
    auth_epoch bigint NOT NULL CHECK (auth_epoch >= 0),
    PRIMARY KEY (source_id, kind, calendar_id),
    CHECK ((kind = 'catalog' AND calendar_id = '') OR (kind = 'events' AND calendar_id <> '')),
    CHECK (octet_length(calendar_id) <= 2048)
);

CREATE TABLE public.calendar_occurrences (
    source_id uuid NOT NULL REFERENCES public.external_sources(id) ON DELETE CASCADE,
    calendar_id text NOT NULL CHECK (calendar_id <> '' AND octet_length(calendar_id) <= 2048),
    occurrence_id text NOT NULL CHECK (occurrence_id <> '' AND octet_length(occurrence_id) <= 1024),
    recurring_event_id text CHECK (recurring_event_id IS NULL OR octet_length(recurring_event_id) <= 1024),
    summary text CHECK (summary IS NULL OR octet_length(summary) <= 2048),
    location text CHECK (location IS NULL OR octet_length(location) <= 4096),
    time_zone text,
    start_at timestamptz,
    end_at timestamptz,
    start_date date,
    end_date date,
    original_start_at timestamptz,
    original_start_date date,
    provider_status text NOT NULL CHECK (provider_status IN ('confirmed', 'tentative', 'cancelled')),
    provider_updated_at timestamptz,
    end_time_unspecified boolean NOT NULL DEFAULT false,
    recurrence text[] NOT NULL DEFAULT '{}',
    attendees_omitted boolean NOT NULL DEFAULT false,
    self_response text NOT NULL CHECK (self_response IN ('accepted', 'declined', 'tentative', 'needsAction', 'organizer', 'unknown')),
    confirmed_at timestamptz,
    last_confirmed_at timestamptz,
    last_attempt_at timestamptz,
    last_confirmed_generation bigint CHECK (last_confirmed_generation IS NULL OR last_confirmed_generation >= 0),
    last_generation bigint NOT NULL DEFAULT 0 CHECK (last_generation >= 0),
    lookup_state text NOT NULL DEFAULT 'found' CHECK (lookup_state IN ('found', 'unknown')),
    error_code text CHECK (error_code IS NULL OR error_code IN (
        'unauthorized', 'forbidden', 'not_found', 'rate_limited', 'timeout', 'upstream',
        'invalid', 'budget', 'interrupted', 'credential_error'
    )),
    PRIMARY KEY (source_id, calendar_id, occurrence_id),
    CHECK (
        (provider_status = 'cancelled' AND start_at IS NULL AND end_at IS NULL AND start_date IS NULL AND end_date IS NULL)
        OR (start_at IS NOT NULL AND end_at IS NOT NULL AND start_at < end_at AND start_date IS NULL AND end_date IS NULL)
        OR (start_date IS NOT NULL AND end_date IS NOT NULL AND start_date < end_date AND start_at IS NULL AND end_at IS NULL)
        OR (lookup_state = 'unknown' AND start_at IS NULL AND end_at IS NULL AND start_date IS NULL AND end_date IS NULL)
    ),
    CHECK (NOT end_time_unspecified OR lookup_state = 'unknown'),
    CHECK ((original_start_at IS NULL OR original_start_date IS NULL) AND
        (start_date IS NULL OR original_start_at IS NULL) AND
        (start_at IS NULL OR original_start_date IS NULL))
);

CREATE TABLE public.calendar_preferences (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    display_timezone text NOT NULL DEFAULT 'Etc/UTC',
    revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
    scheduler_source_cursor uuid REFERENCES public.external_sources(id) ON DELETE SET NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);

INSERT INTO public.calendar_preferences (singleton) VALUES (true);

CREATE TABLE public.source_settings_history (
    source_id uuid NOT NULL REFERENCES public.external_sources(id) ON DELETE CASCADE,
    revision bigint NOT NULL CHECK (revision >= 1),
    label text NOT NULL CHECK (char_length(label) BETWEEN 1 AND 100),
    enabled boolean NOT NULL,
    target_calendar_ids text[] NOT NULL DEFAULT '{}',
    display_timezone text NOT NULL,
    changed_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (source_id, revision)
);

CREATE INDEX calendar_occurrences_expiry_time_idx ON public.calendar_occurrences (end_at) WHERE end_at IS NOT NULL;
CREATE INDEX calendar_occurrences_expiry_date_idx ON public.calendar_occurrences (end_date) WHERE end_date IS NOT NULL;
CREATE INDEX calendar_occurrences_expiry_tombstone_idx ON public.calendar_occurrences (last_confirmed_at) WHERE end_at IS NULL AND end_date IS NULL;
CREATE INDEX source_settings_history_recent_idx ON public.source_settings_history (source_id, revision DESC);

GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE
    public.external_sources,
    public.source_credentials,
    public.source_calendars,
    public.source_status,
    public.calendar_occurrences,
    public.calendar_preferences,
    public.source_settings_history
TO personal_os_runtime;
