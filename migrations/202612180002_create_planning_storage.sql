-- Planning storage is additive; existing Calendar, cursor, and Capture tables are unchanged.
CREATE TABLE public.planning_preferences (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    preparation_minutes integer CHECK (preparation_minutes BETWEEN 0 AND 10080),
    margin_minutes integer CHECK (margin_minutes BETWEEN 0 AND 10080),
    travel_minutes integer CHECK (travel_minutes BETWEEN 0 AND 10080),
    transport text CHECK (transport IS NULL OR transport IN ('walk', 'bicycle', 'transit', 'car', 'other')),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
    updated_at timestamptz NOT NULL DEFAULT now()
);

INSERT INTO public.planning_preferences (singleton) VALUES (true);

CREATE TABLE public.planning_routes (
    route_id uuid PRIMARY KEY,
    origin_alias text COLLATE "C" NOT NULL CHECK (
        origin_alias <> '' AND octet_length(origin_alias) <= 4096 AND origin_alias !~ '[[:cntrl:]]'
    ),
    destination_alias text COLLATE "C" NOT NULL CHECK (
        destination_alias <> '' AND octet_length(destination_alias) <= 4096 AND destination_alias !~ '[[:cntrl:]]'
    ),
    transport text NOT NULL CHECK (transport IN ('walk', 'bicycle', 'transit', 'car', 'other')),
    travel_minutes integer NOT NULL CHECK (travel_minutes BETWEEN 0 AND 10080),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT planning_routes_identity_excl
        EXCLUDE USING hash ((ARRAY[origin_alias, destination_alias, transport]) COLLATE "C" WITH =) NOT DEFERRABLE
);

CREATE TABLE public.planning_overrides (
    source_id uuid NOT NULL,
    calendar_id text NOT NULL,
    occurrence_id text NOT NULL,
    preparation_minutes integer CHECK (preparation_minutes BETWEEN 0 AND 10080),
    margin_minutes integer CHECK (margin_minutes BETWEEN 0 AND 10080),
    travel_minutes integer CHECK (travel_minutes BETWEEN 0 AND 10080),
    transport text CHECK (transport IS NULL OR transport IN ('walk', 'bicycle', 'transit', 'car', 'other')),
    origin_alias text COLLATE "C" CHECK (
        origin_alias IS NULL OR (origin_alias <> '' AND octet_length(origin_alias) <= 4096 AND origin_alias !~ '[[:cntrl:]]')
    ),
    destination_alias text COLLATE "C" CHECK (
        destination_alias IS NULL OR (destination_alias <> '' AND octet_length(destination_alias) <= 4096 AND destination_alias !~ '[[:cntrl:]]')
    ),
    travel_required boolean,
    arrival_advance_minutes integer CHECK (arrival_advance_minutes BETWEEN 0 AND 10080),
    confirmed_kind text NOT NULL CHECK (confirmed_kind = 'timed'),
    confirmed_start_at timestamptz NOT NULL,
    confirmed_end_at timestamptz NOT NULL,
    confirmed_location text CHECK (confirmed_location IS NULL OR octet_length(confirmed_location) <= 4096),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (source_id, calendar_id, occurrence_id),
    FOREIGN KEY (source_id, calendar_id, occurrence_id)
        REFERENCES public.calendar_occurrences (source_id, calendar_id, occurrence_id) ON DELETE CASCADE,
    CHECK (calendar_id <> '' AND octet_length(calendar_id) <= 2048),
    CHECK (occurrence_id <> '' AND octet_length(occurrence_id) <= 1024),
    CHECK (confirmed_start_at < confirmed_end_at),
    CHECK (travel_required IS DISTINCT FROM false OR
        (travel_minutes IS NULL AND transport IS NULL AND origin_alias IS NULL AND destination_alias IS NULL))
);

CREATE TABLE public.planning_settings_history (
    history_id uuid PRIMARY KEY,
    target_kind text NOT NULL CHECK (target_kind IN ('preferences', 'route', 'override')),
    preferences_singleton boolean,
    route_id uuid,
    source_id uuid,
    calendar_id text,
    occurrence_id text,
    revision bigint NOT NULL CHECK (revision >= 1),
    settings jsonb NOT NULL CHECK (jsonb_typeof(settings) = 'object'),
    changed_at timestamptz NOT NULL DEFAULT now(),
    CHECK (
        (target_kind = 'preferences' AND preferences_singleton IS TRUE AND route_id IS NULL AND source_id IS NULL AND calendar_id IS NULL AND occurrence_id IS NULL)
        OR (target_kind = 'route' AND preferences_singleton IS NULL AND route_id IS NOT NULL AND source_id IS NULL AND calendar_id IS NULL AND occurrence_id IS NULL)
        OR (target_kind = 'override' AND preferences_singleton IS NULL AND route_id IS NULL AND source_id IS NOT NULL AND calendar_id IS NOT NULL AND calendar_id <> '' AND octet_length(calendar_id) <= 2048 AND occurrence_id IS NOT NULL AND occurrence_id <> '' AND octet_length(occurrence_id) <= 1024)
    ),
    FOREIGN KEY (preferences_singleton) REFERENCES public.planning_preferences (singleton) ON DELETE CASCADE,
    FOREIGN KEY (route_id) REFERENCES public.planning_routes (route_id) ON DELETE CASCADE,
    FOREIGN KEY (source_id, calendar_id, occurrence_id)
        REFERENCES public.calendar_occurrences (source_id, calendar_id, occurrence_id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX planning_history_preferences_revision_idx
    ON public.planning_settings_history (revision) WHERE target_kind = 'preferences';
CREATE UNIQUE INDEX planning_history_route_revision_idx
    ON public.planning_settings_history (route_id, revision) WHERE target_kind = 'route';
CREATE UNIQUE INDEX planning_history_override_revision_idx
    ON public.planning_settings_history (source_id, calendar_id, occurrence_id, revision) WHERE target_kind = 'override';
CREATE INDEX planning_history_recent_idx
    ON public.planning_settings_history (target_kind, revision DESC);

GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE
    public.planning_preferences,
    public.planning_routes,
    public.planning_overrides,
    public.planning_settings_history
TO personal_os_runtime;
