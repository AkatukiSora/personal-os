-- Departure origin and in-app change notices are additive; existing rows, tables and SQL files are unchanged.
ALTER TABLE public.planning_preferences
    ADD COLUMN origin_alias text COLLATE "C" CHECK (
        origin_alias IS NULL OR (origin_alias <> '' AND octet_length(origin_alias) <= 4096 AND origin_alias !~ '[[:cntrl:]]')
    );

ALTER TABLE public.planning_overrides
    ADD COLUMN origin_unknown boolean NOT NULL DEFAULT false;

ALTER TABLE public.planning_overrides
    ADD CONSTRAINT planning_overrides_origin_unknown_alias_excl CHECK (NOT origin_unknown OR origin_alias IS NULL);

ALTER TABLE public.planning_overrides
    ADD CONSTRAINT planning_overrides_origin_unknown_travel_excl CHECK (NOT origin_unknown OR travel_required IS DISTINCT FROM false);

-- One summary row per occurrence: the first unread "before", the latest "after", and which revision was acknowledged.
CREATE TABLE public.planning_occurrence_changes (
    source_id uuid NOT NULL,
    calendar_id text NOT NULL,
    occurrence_id text NOT NULL,
    before_snapshot jsonb NOT NULL CHECK (jsonb_typeof(before_snapshot) = 'object'),
    after_snapshot jsonb NOT NULL CHECK (jsonb_typeof(after_snapshot) = 'object'),
    notice_revision bigint NOT NULL CHECK (notice_revision >= 1),
    acknowledged_revision bigint NOT NULL DEFAULT 0 CHECK (acknowledged_revision >= 0),
    changed_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (source_id, calendar_id, occurrence_id),
    FOREIGN KEY (source_id, calendar_id, occurrence_id)
        REFERENCES public.calendar_occurrences (source_id, calendar_id, occurrence_id) ON DELETE CASCADE,
    CHECK (acknowledged_revision <= notice_revision)
);

GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE public.planning_occurrence_changes TO personal_os_runtime;
