-- Capture is private plaintext owned by the configured OIDC owner.
CREATE TABLE public.captures (
    id uuid PRIMARY KEY,
    body text NOT NULL CHECK (char_length(body) <= 8000),
    created_at timestamptz NOT NULL DEFAULT now()
);

GRANT SELECT, INSERT ON TABLE public.captures TO personal_os_runtime;
