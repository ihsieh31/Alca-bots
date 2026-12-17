CREATE TABLE governance_budget_reservations (
    user_id TEXT NOT NULL,
    budget_month TEXT NOT NULL,
    request_id TEXT NOT NULL,
    quote_micros INTEGER NOT NULL CHECK (quote_micros > 0),
    actual_micros INTEGER CHECK (actual_micros >= 0),
    PRIMARY KEY (user_id, budget_month, request_id)
) STRICT;
